package aws

import (
	"github.com/pulumi/pulumi-aws/sdk/v7/go/aws/servicediscovery"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

// dnsLabelMax is the 63 characters a DNS label holds. Cloud Map holds each label of a service's name
// to it, and Route 53, which serves a private namespace, holds each label of the namespace's name.
const dnsLabelMax = 63

// checkCloudMapNames refuses a component name that makes a Cloud Map name Cloud Map refuses, which
// it does in the middle of an apply. It bounds only the names the component derives from its own
// name, each one DNS label: the service's when cloudMapServiceName is unset, and the first label of
// the namespace it makes when no namespace is named. A cloudMapServiceName you give may hold dots,
// as an SRV-style _name._tcp does, and is yours. namePrefix shortens neither derived name, so
// checkRoleNames's bound, which namePrefix lifts, does not hold them. When both derived names are
// too long, the one refusal, on cloudMapServiceName, tells the operator to set it and to name a
// namespace too, so one change settles it.
func checkCloudMapNames(name string, namesService, makesNamespace bool) error {
	if len(name) <= dnsLabelMax {
		return nil
	}
	switch {
	case !namesService && makesNamespace:
		return core.InputErrorf("cloudMapServiceName", "the component's name %q is longer than the %d characters a DNS label takes, and it names both the Cloud Map service and the namespace %q: set cloudMapServiceName and name a namespace, or shorten the component's name", name, dnsLabelMax, name+".internal")
	case !namesService:
		return core.InputErrorf("cloudMapServiceName", "the Cloud Map service name %q, the component's name, is longer than the %d characters a DNS label takes: set cloudMapServiceName, or shorten the component's name", name, dnsLabelMax)
	case makesNamespace:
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
