package provider_test

import (
	"testing"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	pproperty "github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/provider"
)

func constructWith(t *testing.T, prov p.Provider, typ, name string, inputs map[string]pproperty.Value) (*pulumitest.Mocks, error) {
	t.Helper()
	m := &pulumitest.Mocks{Preview: true}
	server, err := integration.NewServer(t.Context(), "envoy-infra", semver.MustParse("0.0.1"),
		integration.WithProvider(prov), integration.WithMocks(m))
	require.NoError(t, err)
	_, err = server.Construct(p.ConstructRequest{
		Urn:    resource.NewURN("s", "p", "", tokens.Type(typ), name),
		DryRun: true,
		Inputs: pproperty.NewMap(inputs),
	})
	return m, err
}

func TestThePluginRefusesAWSDispatchAtPreview(t *testing.T) {
	prov, err := provider.Plugin()
	require.NoError(t, err)
	for _, row := range []struct {
		name   string
		inputs map[string]pproperty.Value
	}{
		{"its own Aurora cluster", nil},
		{"an existing database server", map[string]pproperty.Value{
			"existingDatabaseServer": pproperty.New(pproperty.NewMap(map[string]pproperty.Value{
				"endpoint":        pproperty.New("db.internal.example"),
				"masterSecretArn": pproperty.New("arn:aws:secretsmanager:us-west-2:111122223333:secret:example-master"),
				"masterUsername":  pproperty.New("example_admin"),
				"securityGroupId": pproperty.New("sg-db"),
			})),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, err := constructWith(t, prov, "envoy-infra:aws:Dispatch", "dispatch", row.inputs)
			require.EqualError(t, err, "envoy-infra:aws:Dispatch dispatch: refused: Dispatch's search needs the Postgres extension "+
				"pg_textsearch, which neither Aurora nor RDS offers, so the Dispatch this component would deploy fails its first "+
				"migration; it registers nothing")
			require.Empty(t, m.Types(), "the refusal comes before any resource")
		})
	}
}

func TestThePluginServesEveryOtherComponentAsNewDoes(t *testing.T) {
	plugin, err := provider.Plugin()
	require.NoError(t, err)
	built, err := provider.New()
	require.NoError(t, err)
	for typ := range servedSchema(t).Resources {
		if typ == "envoy-infra:aws:Dispatch" {
			continue
		}
		t.Run(typ, func(t *testing.T) {
			_, served := constructWith(t, plugin, typ, "example", nil)
			_, direct := constructWith(t, built, typ, "example", nil)
			require.Equal(t, direct, served)
		})
	}
}
