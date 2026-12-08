package gcp

import (
	"context"
	"fmt"
	"maps"
	"os"

	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

const (
	awaitProofName           = "example-dispatch"
	awaitProofNamespace      = "dispatch-await-proof"
	awaitProofDeploymentType = "kubernetes:apps/v1:Deployment"
	// This is the provider's resource timeout, not a second rollout deadline.
	awaitProofTimeout = "3m"
)

// dispatchAwaitProofProgram runs only in the test binary's explicit Pulumi program mode.
// The Kubernetes half still builds its own provider, Deployments, pods and credentials.
// Plain cluster values and literal database outputs keep the fixture off cloud services.
func dispatchAwaitProofProgram(ctx *pulumi.Context) error {
	kubeconfig, err := os.ReadFile(os.Getenv("KUBECONFIG"))
	if err != nil {
		return fmt.Errorf("read the kind kubeconfig: %w", err)
	}
	cfg := config.New(ctx, "")
	args := &DispatchArgs{
		Region:             "us-central1",
		Hostname:           awaitProofName,
		Namespace:          pulumi.StringRef(awaitProofNamespace),
		EnvoyImage:         cfg.Require("envoyImage"),
		CloudSqlProxyImage: cfg.Require("proxyImage"),
		NatsAudience:       "dispatch-await-proof.example",
		NatsUrl:            pulumi.String("nats://example-nats.dispatch-await-proof.svc.cluster.local:4222"),
		NatsInCluster:      pulumi.BoolRef(true),
		AllowedNamespaces:  []string{awaitProofNamespace},
		Replicas:           pulumi.IntRef(2),
		ListenerReplicas:   pulumi.IntRef(1),
		// Keep the real resource resolver and its Autopilot floor, without reserving
		// the production defaults for these small HTTP fixture processes.
		AppCpu:      pulumi.StringRef("400m"),
		AppMemory:   pulumi.StringRef("384Mi"),
		ProxyCpu:    pulumi.StringRef("100m"),
		ProxyMemory: pulumi.StringRef("128Mi"),
	}
	s, err := newDispatchSettings(args)
	if err != nil {
		return err
	}
	if err := ctx.RegisterStackTransform(dispatchAwaitProofDeployment); err != nil {
		return err
	}
	comp := &Dispatch{}
	if err := ctx.RegisterComponentResource(dispatchType, "await-proof", comp); err != nil {
		return err
	}
	cloud := &dispatchCluster{
		name:       pulumi.String("dispatch-await-proof").ToStringOutput(),
		issuer:     pulumi.String("https://kubernetes.default.svc.cluster.local").ToStringOutput(),
		kubeconfig: pulumi.ToSecret(pulumi.String(kubeconfig)).(pulumi.StringOutput),
	}
	// No RandomPassword resource is registered: the constructor reads Result alone.
	literalSecret := func(value string) *random.RandomPassword {
		return &random.RandomPassword{Result: pulumi.ToSecret(pulumi.String(value)).(pulumi.StringOutput)}
	}
	database := &dispatchDatabase{
		connectionName: pulumi.String("example-project:us-central1:example-database").ToStringOutput(),
		password:       literalSecret("fixture-database-password"),
		signing:        []*random.RandomPassword{literalSecret("fixture-signing-key-not-for-authentication")},
		listenerToken:  literalSecret("fixture-listener-token"),
		agentToken:     pulumi.ToSecret(pulumi.String("fixture-agent-token")).(pulumi.StringOutput),
	}
	if _, err := newDispatchKubernetes(ctx, comp, "await-proof", args, s, cloud, database); err != nil {
		return err
	}
	ctx.Export("namespace", pulumi.String(s.namespace))
	ctx.Export("appDeployment", pulumi.String(s.hostname))
	ctx.Export("listenerDeployment", pulumi.String(s.hostname+"-listener"))
	ctx.Export("envoyImage", pulumi.String(s.images.envoy))
	ctx.Export("proxyImage", pulumi.String(s.images.proxy))
	return nil
}

// dispatchAwaitProofDeployment declares generic consumer settings without importing a
// deployment program: force SSA ownership on the app and listener, and hold the app
// available for 60 seconds before replacing its old pods. The front-door name is
// included in the ownership match, but this sandbox declares no front door.
// spec.replicas, strategies, probes, placement and skipAwait remain the constructor's.
func dispatchAwaitProofDeployment(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	if args.Type != awaitProofDeploymentType {
		return nil
	}
	if args.Name != awaitProofName && args.Name != awaitProofName+"-listener" && args.Name != awaitProofName+"-tailnet" {
		return nil
	}
	props := maps.Clone(args.Props)
	metadata := maps.Clone(props["metadata"].(pulumi.Map))
	annotations := pulumi.Map{}
	if existing, ok := metadata["annotations"].(pulumi.Map); ok {
		maps.Copy(annotations, existing)
	}
	annotations["pulumi.com/patchForce"] = pulumi.String("true")
	metadata["annotations"] = annotations
	props["metadata"] = metadata
	if args.Name == awaitProofName {
		spec := maps.Clone(props["spec"].(pulumi.Map))
		spec["minReadySeconds"] = pulumi.Int(60)
		props["spec"] = spec
	}
	opts := args.Opts
	opts.CustomTimeouts = &pulumi.CustomTimeouts{Create: awaitProofTimeout, Update: awaitProofTimeout, Delete: awaitProofTimeout}
	return &pulumi.ResourceTransformResult{Props: props, Opts: opts}
}
