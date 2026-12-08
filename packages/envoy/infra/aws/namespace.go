package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// dnsLabelMax is the 63 characters a DNS label holds, which Cloud Map holds a service's name and each
// label of a namespace's name to.
const dnsLabelMax = 63

// checkCloudMapNames refuses a component name that makes a Cloud Map name Cloud Map refuses, which
// it does in the middle of an apply: the service's name, cloudMapServiceName or the component's name,
// and, when the component makes its namespace, that namespace's first label, the component's name.
// namePrefix shortens neither, so checkRoleNames's bound, which namePrefix lifts, does not hold them.
func checkCloudMapNames(name, serviceName string, makesNamespace bool) error {
	if len(serviceName) > dnsLabelMax {
		return core.InputErrorf("cloudMapServiceName", "the Cloud Map service name %q is longer than the %d characters a DNS label takes: set cloudMapServiceName, or shorten the component's name", serviceName, dnsLabelMax)
	}
	if makesNamespace && len(name) > dnsLabelMax {
		return core.InputErrorf("cloudMapNamespaceName", "the namespace %q the component makes has a first label longer than the %d characters a DNS label takes: name a namespace, or shorten the component's name", name+".internal", dnsLabelMax)
	}
	return nil
}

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
