package gcp

import (
	"context"
	"fmt"
	"slices"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
)

func withdrawProofsFirst(ctx *pulumi.Context, urn, namespace string, kubeconfig pulumi.StringInput) (pulumi.ResourceTransform, error) {
	hook, err := ctx.RegisterResourceHook(urn+"::proofs", func(*pulumi.ResourceHookArgs) error {
		known, err := internals.UnsafeAwaitOutput(ctx.Context(), kubeconfig.ToStringOutput())
		if err != nil {
			return err
		}
		text, ok := known.Value.(string)
		if !ok {
			return fmt.Errorf("the kubeconfig of %s is not known, so the proof of its accounts cannot be taken away", urn)
		}
		return accountgate.Withdraw(ctx.Context(), text, namespace, clock.Real())
	}, nil)
	if err != nil {
		return nil, err
	}
	return func(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
		if args.Type != statefulSetType {
			return nil
		}
		return bindHooks(args, func(hooks *pulumi.ResourceHookBinding) {
			hooks.BeforeCreate = append(slices.Clone(hooks.BeforeCreate), hook)
			hooks.BeforeUpdate = append(slices.Clone(hooks.BeforeUpdate), hook)
		})
	}, nil
}
