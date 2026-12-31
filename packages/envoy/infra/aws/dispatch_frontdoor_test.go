package aws_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestDispatchALBTrustsTheConfiguredProxySubnets(t *testing.T) {
	in := inputs(t, *listenerDispatchArgs(), fromUpstream)
	ranges := property.New(property.NewArray([]property.Value{property.New("10.7.1.0/24"), property.New("10.7.2.0/24")}))
	in["listener"] = property.New(in["listener"].AsMap().Set("trustedProxyRanges", ranges))
	m, _, err := constructDispatchFrom(t, "dispatch", in)
	require.NoError(t, err)
	children := childrenOf(t, m)
	env, _ := dispatchContainerOf(t, children)
	require.Equal(t, "append", env["DISPATCH_TRUSTED_PROXY_MODE"])
	require.Equal(t, "10.7.1.0/24,10.7.2.0/24", env["DISPATCH_TRUSTED_PROXY_RANGES"])

	ingress := children["dispatch-task-ingress-shared-alb"].Inputs
	require.Equal(t, "sg-alb", ingress["sourceSecurityGroupId"].StringValue())
	require.Equal(t, 8766.0, ingress["fromPort"].NumberValue())
	require.Equal(t, 8766.0, ingress["toPort"].NumberValue())
}

func TestDispatchALBRefusesAnAllPeersProxyRange(t *testing.T) {
	in := inputs(t, *listenerDispatchArgs(), fromUpstream)
	ranges := property.New(property.NewArray([]property.Value{property.New("0.0.0.0/0")}))
	in["listener"] = property.New(in["listener"].AsMap().Set("trustedProxyRanges", ranges))
	_, _, err := constructDispatchFrom(t, "dispatch", in)
	require.ErrorContains(t, err, "listener.trustedProxyRanges")
}

func TestDispatchTailnetTrustsOnlyTheSidecarsLoopbackAddress(t *testing.T) {
	children, err := runDefaultDispatch(t, minimalDispatchArgs())
	require.NoError(t, err)
	env, _ := dispatchContainerOf(t, children)
	require.Equal(t, "append", env["DISPATCH_TRUSTED_PROXY_MODE"])
	require.Equal(t, "127.0.0.1/32", env["DISPATCH_TRUSTED_PROXY_RANGES"])
}
