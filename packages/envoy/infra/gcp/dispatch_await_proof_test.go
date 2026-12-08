package gcp

import (
	"context"
	"fmt"
	"maps"
	"os"
	"time"

	"github.com/pulumi/pulumi-random/sdk/v4/go/random"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

const (
	awaitProofName           = "example-dispatch"
	awaitProofNamespace      = "dispatch-await-proof"
	awaitProofDeploymentType = "kubernetes:apps/v1:Deployment"
	// awaitProofStepAnnotation changes on both pod templates at every Apply, so the
	// listener rolls in Apply 2 although its image stays the healthy one.
	awaitProofStepAnnotation = "await-proof/step"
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
		ExistingNamespace:  pulumi.BoolRef(true),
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
	transform := dispatchAwaitProofDeployment(cfg.Require("phase"), cfg.Require("listenerImage"),
		time.Duration(cfg.RequireInt("appUpdateDelaySeconds"))*time.Second)
	if err := ctx.RegisterStackTransform(transform); err != nil {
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
	ctx.Export("listenerImage", pulumi.String(cfg.Require("listenerImage")))
	ctx.Export("proxyImage", pulumi.String(s.images.proxy))
	return nil
}

// dispatchAwaitProofDeployment declares generic consumer settings without importing a
// deployment program: force SSA ownership on the app and listener, and hold the app
// available for 60 seconds before replacing its old pods. The front-door name is
// included in the ownership match, but this sandbox declares no front door.
// spec.replicas, strategies, probes, placement and skipAwait remain the constructor's.
//
// It also stages the shared-informer case: both pod templates carry the Apply's phase, the
// listener keeps listenerImage, and the app's template annotation resolves only after
// appDelay. The listener's update then reaches the shared provider first, and the app's update,
// to the constructor's envoyImage, follows it.
func dispatchAwaitProofDeployment(phase, listenerImage string, appDelay time.Duration) pulumi.ResourceTransform {
	return func(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
		if args.Type != awaitProofDeploymentType {
			return nil
		}
		app, listener := args.Name == awaitProofName, args.Name == awaitProofName+"-listener"
		if !app && !listener && args.Name != awaitProofName+"-tailnet" {
			return nil
		}
		props := maps.Clone(args.Props)
		metadata := awaitProofMapAt(props, "metadata", args.Name)
		annotations := pulumi.Map{}
		if existing, ok := metadata["annotations"].(pulumi.Map); ok {
			maps.Copy(annotations, existing)
		}
		annotations["pulumi.com/patchForce"] = pulumi.String("true")
		metadata["annotations"] = annotations
		if app || listener {
			spec := awaitProofMapAt(props, "spec", args.Name)
			if app {
				spec["minReadySeconds"] = pulumi.Int(60)
			}
			template := awaitProofMapAt(spec, "template", args.Name)
			templateMetadata := awaitProofMapAt(template, "metadata", args.Name)
			templateAnnotations := pulumi.Map{}
			if existing, ok := templateMetadata["annotations"].(pulumi.Map); ok {
				maps.Copy(templateAnnotations, existing)
			}
			var step pulumi.StringInput = pulumi.String(phase)
			if app && appDelay > 0 {
				// The transform's result is marshaled after this resolves, so only the app's
				// registration waits; the provider's own await and timeout are unchanged.
				step = pulumi.String(phase).ToStringOutput().ApplyT(func(value string) string {
					time.Sleep(appDelay)
					return value
				}).(pulumi.StringOutput)
			}
			templateAnnotations[awaitProofStepAnnotation] = step
			templateMetadata["annotations"] = templateAnnotations
			if listener {
				podSpec := awaitProofMapAt(template, "spec", args.Name)
				containers, ok := podSpec["containers"].(pulumi.Array)
				if !ok {
					panic(fmt.Errorf("await proof: Deployment %s has no containers array", args.Name))
				}
				containers = append(pulumi.Array(nil), containers...)
				replaced := false
				for i, item := range containers {
					container, ok := item.(pulumi.Map)
					if !ok || container["name"] != pulumi.String("envoy-listener") {
						continue
					}
					container = maps.Clone(container)
					container["image"] = pulumi.String(listenerImage)
					containers[i], replaced = container, true
				}
				if !replaced {
					panic(fmt.Errorf("await proof: Deployment %s has no envoy-listener container", args.Name))
				}
				podSpec["containers"] = containers
			}
		}
		opts := args.Opts
		opts.CustomTimeouts = &pulumi.CustomTimeouts{Create: awaitProofTimeout, Update: awaitProofTimeout, Delete: awaitProofTimeout}
		return &pulumi.ResourceTransformResult{Props: props, Opts: opts}
	}
}

// awaitProofMapAt replaces parent[key] with a shallow copy and returns it, so a transform
// edits its own copy of the engine's nested map.
func awaitProofMapAt(parent pulumi.Map, key, deployment string) pulumi.Map {
	child, ok := parent[key].(pulumi.Map)
	if !ok {
		panic(fmt.Errorf("await proof: Deployment %s has no %s map", deployment, key))
	}
	child = maps.Clone(child)
	parent[key] = child
	return child
}
