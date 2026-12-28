package providers

import (
	"context"
	"fmt"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
)

func Require(ctx context.Context, component, pkg string, opts ...pulumi.ResourceOption) error {
	ro, err := pulumi.NewResourceOptions(opts...)
	if err != nil {
		return fmt.Errorf("%s: read its resource options: %w", component, err)
	}
	for _, prov := range ro.Providers {
		out, err := internals.UnsafeAwaitOutput(ctx, prov.URN())
		if err != nil {
			return fmt.Errorf("%s: read the URN of a provider it was given: %w", component, err)
		}
		urn, ok := out.Value.(pulumi.URN)
		if !ok {
			return fmt.Errorf("%s: a provider it was given has no known URN", component)
		}
		if resource.URN(urn).Type().Name() == tokens.TypeName(pkg) {
			return nil
		}
	}
	return fmt.Errorf("%s needs a %q provider in its providers option", component, pkg)
}
