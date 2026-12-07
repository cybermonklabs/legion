package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// namespace is the private DNS namespace a component registers its service in: its id and its
// name.
type namespace struct {
	id, name pulumi.StringOutput
}

// newNamespace registers <name>-namespace, the private DNS namespace <name>.internal in vpcId.
func newNamespace(ctx *pulumi.Context, name string, vpcId pulumi.StringInput, tags pulumi.StringMap,
	child []pulumi.ResourceOption,
) (namespace, error) {
	ns, err := servicediscovery.NewPrivateDnsNamespace(ctx, name+"-namespace", &servicediscovery.PrivateDnsNamespaceArgs{
		Name: pulumi.String(name + ".internal"),
		Vpc:  vpcId,
		Tags: tags,
	}, child...)
	if err != nil {
		return namespace{}, err
	}
	return namespace{id: ns.ID().ToStringOutput(), name: ns.Name}, nil
}

// resolveNamespace returns the namespace the consumer names, or makes <name>.internal in vpcId
// (newNamespace) when it names none; the resolver has refused half of one.
func resolveNamespace(ctx *pulumi.Context, name string, id, nsName pulumi.StringInput, vpcId pulumi.StringInput,
	tags pulumi.StringMap, child []pulumi.ResourceOption,
) (namespace, error) {
	if id != nil {
		return namespace{id: id.ToStringOutput(), name: nsName.ToStringOutput()}, nil
	}
	return newNamespace(ctx, name, vpcId, tags, child)
}
