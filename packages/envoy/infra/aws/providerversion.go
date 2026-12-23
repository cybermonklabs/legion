package aws

import (
	"context"
	"fmt"

	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	awsprovider "github.com/sjawhar/envoy/infra/aws-provider"
	"github.com/sjawhar/envoy/infra/core"
)

// requirePatchedAWS refuses, before NatsService registers anything, an aws provider in opts whose
// plugin version, as the engine recorded it, is not the corrected plugin's that aws-provider/
// builds: absent, unreadable or another version. Every published aws plugin drops the empty custom
// health config NatsService gives its Cloud Map service: it creates a new service with no custom
// health check, and plans to replace one created with failureThreshold 1. The engine records a
// provider's requested version in the provider's outputs. The component reads them from the
// consumer's provider in a program, and from the state the SDK reads back
// (pulumi:pulumi:getResource) for the provider reference a plugin Construct is given. The SDK
// exposes those outputs only through InternalGetRawOutputs, which it marks internal.
// providers.Require has already found an aws provider in opts.
func requirePatchedAWS(ctx context.Context, opts ...pulumi.ResourceOption) error {
	patched := awsprovider.Read().Version
	ro, err := pulumi.NewResourceOptions(opts...)
	if err != nil {
		return fmt.Errorf("read its resource options: %w", err)
	}
	for _, prov := range ro.Providers {
		out, err := internals.UnsafeAwaitOutput(ctx, prov.URN())
		if err != nil {
			return fmt.Errorf("read the URN of a provider it was given: %w", err)
		}
		urn, ok := out.Value.(pulumi.URN)
		if !ok || resource.URN(urn).Type().Name() != tokens.TypeName("aws") {
			continue
		}
		version, err := recordedVersion(ctx, prov)
		if err != nil {
			return core.InputErrorf("providers", "the aws provider in providers has no plugin version this component can read (%v): give it version %s, the corrected aws plugin, with its pluginDownloadURL", err, patched)
		}
		if version != patched {
			return core.InputErrorf("providers", "the aws provider in providers runs aws plugin %q; give it version %s, the corrected aws plugin, with its pluginDownloadURL: a published aws plugin drops the Cloud Map service's empty custom health config, so it creates a new service with no custom health check and replaces one created with failureThreshold 1", version, patched)
		}
		return nil
	}
	return core.InputErrorf("providers", "providers holds no aws provider whose URN names it")
}

// recordedVersion returns the plugin version the engine recorded in prov's outputs.
func recordedVersion(ctx context.Context, prov pulumi.ProviderResource) (string, error) {
	p, ok := prov.(*aws.Provider)
	if !ok {
		return "", fmt.Errorf("it is a %T, not an aws provider the SDK read back", prov)
	}
	out, err := internals.UnsafeAwaitOutput(ctx, pulumi.InternalGetRawOutputs(&p.ResourceState))
	if err != nil {
		return "", fmt.Errorf("its outputs failed: %w", err)
	}
	if !out.Known {
		return "", fmt.Errorf("its outputs are unknown")
	}
	outputs, ok := out.Value.(resource.PropertyMap)
	if !ok {
		return "", fmt.Errorf("its outputs are a %T", out.Value)
	}
	version, ok := outputs["version"]
	if !ok || version.IsNull() {
		return "", fmt.Errorf("its outputs hold no version")
	}
	if !version.IsString() {
		return "", fmt.Errorf("its version is a %s, not a string", version.TypeString())
	}
	if version.StringValue() == "" {
		return "", fmt.Errorf("its version is empty")
	}
	return version.StringValue(), nil
}
