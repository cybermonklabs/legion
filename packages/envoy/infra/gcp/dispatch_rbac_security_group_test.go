package gcp_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

const exampleRbacSecurityGroup = "gke-security-groups@example.com"

type dispatchRbacSecurityGroupMode struct {
	name      string
	args      func() *gcp.DispatchArgs
	run       func(*testing.T, *gcp.DispatchArgs) (*pulumitest.Mocks, error)
	providers []string
}

var (
	dispatchRbacDefaultMode = dispatchRbacSecurityGroupMode{
		name: "the default mode",
		args: dispatchArgs,
		run: func(t *testing.T, args *gcp.DispatchArgs) (*pulumitest.Mocks, error) {
			t.Helper()
			return runDispatch(t, args, true)
		},
		providers: []string{gcpProviderType, randomProviderType, tailscaleProviderType},
	}
	dispatchRbacClusterOnlyMode = dispatchRbacSecurityGroupMode{
		name:      "clusterOnly",
		args:      dispatchClusterOnlyArgs,
		run:       runDispatchClusterOnly,
		providers: []string{gcpProviderType},
	}
	dispatchRbacModes = []dispatchRbacSecurityGroupMode{dispatchRbacDefaultMode, dispatchRbacClusterOnlyMode}
)

func TestDispatchSetsTheRbacSecurityGroup(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchRbacModes {
		t.Run(mode.name, func(t *testing.T) {
			args := mode.args()
			args.RbacSecurityGroup = pulumi.StringRef(exampleRbacSecurityGroup)
			_, err := gcp.ResolveDispatch(args)
			require.NoError(t, err)
			m, err := mode.run(t, args)
			require.NoError(t, err)
			cluster := m.One(t, clusterType).Inputs.Mappable()
			require.Equal(t, map[string]any{"securityGroup": exampleRbacSecurityGroup}, cluster["authenticatorGroupsConfig"])
		})
	}
}

func TestDispatchRefusesTheRbacSecurityGroup(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		mode  dispatchRbacSecurityGroupMode
		args  func() *gcp.DispatchArgs
		group string
		want  string
	}{
		{"beside existingCluster", dispatchRbacDefaultMode, existingClusterArgs, exampleRbacSecurityGroup,
			"rbacSecurityGroup configures the cluster the component makes, which existingCluster replaces with a cluster the component does not make"},
		{"another group's address", dispatchRbacDefaultMode, dispatchArgs, "private-acme-members@example.com",
			`rbacSecurityGroup "private-acme-members@example.com" must be gke-security-groups@ followed by a lowercase domain name`},
		{"the prefix with no domain", dispatchRbacDefaultMode, dispatchArgs, "gke-security-groups@",
			`rbacSecurityGroup "gke-security-groups@" must be gke-security-groups@ followed by a lowercase domain name`},
		{"a domain of one label", dispatchRbacDefaultMode, dispatchArgs, "gke-security-groups@example",
			`rbacSecurityGroup "gke-security-groups@example" must be gke-security-groups@ followed by a lowercase domain name`},
		{"an uppercase domain", dispatchRbacDefaultMode, dispatchArgs, "gke-security-groups@Example.com",
			`rbacSecurityGroup "gke-security-groups@Example.com" must be gke-security-groups@ followed by a lowercase domain name`},
		{"a trailing space", dispatchRbacDefaultMode, dispatchArgs, "gke-security-groups@example.com ",
			`rbacSecurityGroup "gke-security-groups@example.com " must be gke-security-groups@ followed by a lowercase domain name`},
		{"another group's address under clusterOnly", dispatchRbacClusterOnlyMode, dispatchClusterOnlyArgs, "private-acme-members@example.com",
			`rbacSecurityGroup "private-acme-members@example.com" must be gke-security-groups@ followed by a lowercase domain name`},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args()
			args.RbacSecurityGroup = pulumi.StringRef(row.group)
			_, err := gcp.ResolveDispatch(args)
			require.ErrorContains(t, err, row.want)
			requireInputError(t, err, "rbacSecurityGroup")
			m, err := row.mode.run(t, args)
			require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
			require.ElementsMatch(t, row.mode.providers, m.Types(), "the program's own providers registered and nothing of the component's")
		})
	}
}

func TestDispatchRendersNoRbacSecurityGroupWhenUnset(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchRbacModes {
		t.Run(mode.name, func(t *testing.T) {
			m, err := mode.run(t, mode.args())
			require.NoError(t, err)
			_, ok := m.One(t, clusterType).Inputs["authenticatorGroupsConfig"]
			require.False(t, ok, "the cluster carries authenticatorGroupsConfig with rbacSecurityGroup unset")
		})
	}
}

func TestDispatchRbacSecurityGroupChangesOnlyTheCluster(t *testing.T) {
	t.Parallel()
	cluster := dispatchPlanKey{clusterType, "example-dispatch", dispatchURN}
	want := dispatchPlanStep{op: stepChanged, differ: []string{"inputs.authenticatorGroupsConfig", "propertyDependencies.authenticatorGroupsConfig"}}
	for _, mode := range dispatchRbacModes {
		t.Run(mode.name, func(t *testing.T) {
			before, after := mode.args(), mode.args()
			after.RbacSecurityGroup = pulumi.StringRef(exampleRbacSecurityGroup)
			plan := deriveDispatchPlan(t, before, after)
			lines := plan.lines()
			for _, line := range lines {
				t.Log(line)
			}
			printed := strings.Join(lines, "\n")
			require.Equal(t, want, plan[cluster], "the Cluster's step; the derived plan, by type, name and parent:\n%s", printed)
			for key, step := range plan {
				if key != cluster {
					require.Equal(t, stepSame, step.op, "%s %s parent=%s; the derived plan, by type, name and parent:\n%s", key.typ, key.name, key.parent, printed)
				}
			}
		})
	}
}
