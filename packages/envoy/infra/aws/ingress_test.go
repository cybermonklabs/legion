package aws_test

import (
	"reflect"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func ingressRun(t *testing.T, component string, named, suppliedGroup, sources bool) (map[string]pulumitest.Registration, error) {
	t.Helper()
	setSources := func(args any) {
		if !sources {
			return
		}
		value := reflect.ValueOf(args).Elem()
		groups, cidrs := value.FieldByName("ClientSecurityGroupIds"), value.FieldByName("IngressCidrBlocks")
		require.True(t, groups.IsValid() && cidrs.IsValid(), "ingress inputs are available")
		groups.Set(reflect.ValueOf([]pulumi.StringInput{pulumi.String("sg-client-a"), pulumi.String("sg-client-b")}))
		cidrs.Set(reflect.ValueOf([]string{"192.0.2.0/24", "198.51.100.0/24"}))
	}
	if component == "nats" {
		args := minimalNatsArgs()
		if named {
			args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), []pulumi.StringInput{pulumi.String("subnet-a")}
		}
		if suppliedGroup {
			args.SecurityGroupId = pulumi.String("sg-existing")
		}
		setSources(args)
		m, _, err := run(t, args, true)
		if err != nil {
			return nil, err
		}
		return childrenOf(t, m), nil
	}
	args := minimalListenerArgs()
	args.ApiTokenSecretArn, args.ApiTokenSecretVersionId = pulumi.String("secret-example"), pulumi.String("version-example")
	if named {
		args.VpcId, args.SubnetIds = pulumi.String("vpc-example"), []pulumi.StringInput{pulumi.String("subnet-a")}
	}
	if suppliedGroup {
		args.SecurityGroupId = pulumi.String("sg-existing")
	}
	setSources(args)
	m, _, err := runListener(t, args, true)
	if err != nil {
		return nil, err
	}
	return childrenOf(t, m), nil
}

func ingressSources(t *testing.T, children map[string]pulumitest.Registration, port float64) ([]string, []string) {
	t.Helper()
	var groups, cidrs []string
	for _, r := range children {
		if r.Type != ruleType {
			continue
		}
		v := r.Inputs.Mappable()
		if v["type"] != "ingress" || v["fromPort"] != port || v["toPort"] != port {
			continue
		}
		if group, ok := v["sourceSecurityGroupId"].(string); ok {
			groups = append(groups, group)
		}
		for _, cidr := range anySlice(v["cidrBlocks"]) {
			cidrs = append(cidrs, cidr.(string))
		}
	}
	return groups, cidrs
}

func TestIngressInAGivenNetworkAdmitsOnlyNamedClients(t *testing.T) {
	for _, row := range []struct {
		name string
		port float64
	}{{"nats", 4222}, {"listener", 9020}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := ingressRun(t, row.name, true, false, true)
			require.NoError(t, err)
			groups, cidrs := ingressSources(t, children, row.port)
			require.ElementsMatch(t, []string{"sg-client-a", "sg-client-b"}, groups)
			require.ElementsMatch(t, []string{"192.0.2.0/24", "198.51.100.0/24"}, cidrs)
		})
	}
}

func TestIngressRefusesAGivenNetworkWithNoClients(t *testing.T) {
	for _, component := range []string{"nats", "listener"} {
		t.Run(component, func(t *testing.T) {
			_, err := ingressRun(t, component, true, false, false)
			requireInputError(t, err, "clientSecurityGroupIds")
			require.ErrorContains(t, err, "ingressCidrBlocks")
		})
	}
}

func TestIngressInAMadeNetworkKeepsTheVpcCidr(t *testing.T) {
	for _, row := range []struct {
		name string
		port float64
	}{{"nats", 4222}, {"listener", 9020}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := ingressRun(t, row.name, false, false, true)
			require.NoError(t, err)
			groups, cidrs := ingressSources(t, children, row.port)
			require.ElementsMatch(t, []string{"sg-client-a", "sg-client-b"}, groups)
			require.ElementsMatch(t, []string{"10.0.0.0/16", "192.0.2.0/24", "198.51.100.0/24"}, cidrs)
		})
	}
}

func TestIngressOnANamedGroupMakesNoRules(t *testing.T) {
	for _, row := range []struct {
		name string
		port float64
	}{{"nats", 4222}, {"listener", 9020}} {
		t.Run(row.name, func(t *testing.T) {
			children, err := ingressRun(t, row.name, true, true, false)
			require.NoError(t, err)
			groups, cidrs := ingressSources(t, children, row.port)
			require.Empty(t, groups)
			require.Empty(t, cidrs)
		})
	}
}
