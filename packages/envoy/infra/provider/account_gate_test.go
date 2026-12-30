package provider_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/infra/provider"
	"github.com/sjawhar/envoy/natsproof"
)

const accountGateURN resource.URN = "urn:pulumi:test::example::envoy-infra:index:AccountGate::accounts"

var (
	_ infer.CustomResource[provider.AccountGateInputs, provider.AccountGateState] = (*provider.AccountGate)(nil)
	_ infer.CustomCheck[provider.AccountGateInputs]                               = (*provider.AccountGate)(nil)
	_ infer.CustomDiff[provider.AccountGateInputs, provider.AccountGateState]     = (*provider.AccountGate)(nil)
	_ infer.CustomUpdate[provider.AccountGateInputs, provider.AccountGateState]   = (*provider.AccountGate)(nil)
)

func accountGateInputs(hub *accountgatetest.Hub, text string) property.Map {
	object := func(values map[string]property.Value) property.Value { return property.New(property.NewMap(values)) }
	return property.NewMap(map[string]property.Value{
		"kubeconfig": property.New(hub.Kubeconfig).WithSecret(true), "namespace": property.New(accountgatetest.Namespace),
		"statefulSetName": property.New(accountgatetest.StatefulSet), "serviceName": property.New(accountgatetest.Service),
		"accounts": property.New(hub.Digest(text)), "fileConfigMapName": property.New(hub.FileConfigMap(text)), "rollPartition": property.New(0.0),
		"compareJob": object(map[string]property.Value{
			"namespace": property.New(accountgatetest.JobNamespace), "serviceAccountName": property.New(accountgatetest.JobAccount),
			"image": property.New(accountgatetest.Image), "podLabels": object(map[string]property.Value{"example": property.New("label")}),
		}),
	})
}

// A preview of the first deploy and of a later one asks the cluster nothing. An update always asks, and
// compares only where something changed. One that fails gives no new state, so the next one compares.
func TestAccountGateCompareAsksInAnUpdateAndNeverInAPreview(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.Start(t), censusServer(t)
	text := hub.File(accountgatetest.Accounts)
	digest := hub.Digest(text)
	checked, err := server.Check(p.CheckRequest{Urn: accountGateURN, Inputs: accountGateInputs(hub, text)})
	require.NoError(t, err)
	require.Empty(t, checked.Failures)
	inputs := checked.Inputs

	_, err = server.Create(p.CreateRequest{Urn: accountGateURN, Properties: inputs, DryRun: true})
	require.NoError(t, err)
	require.Empty(t, hub.Requests())
	created, err := server.Create(p.CreateRequest{Urn: accountGateURN, Properties: inputs})
	require.NoError(t, err)
	require.Equal(t, 1, hub.Jobs())
	require.Equal(t, digest, hub.Proofs(accountgatetest.Namespace)[natsproof.LayoutKey])

	hub.Requests()
	diff, err := server.Diff(p.DiffRequest{ID: created.ID, Urn: accountGateURN, State: created.Properties, Inputs: inputs, OldInputs: inputs})
	require.NoError(t, err)
	require.True(t, diff.HasChanges)
	require.Empty(t, diff.DetailedDiff)
	update := func(state property.Map, dry bool) (property.Map, error) {
		updated, err := server.Update(p.UpdateRequest{ID: created.ID, Urn: accountGateURN, State: state, Inputs: inputs, OldInputs: inputs, DryRun: dry})
		return updated.Properties, err
	}
	hub.SetProof(natsproof.LayoutKey, "")
	previewed, err := update(created.Properties, true)
	require.NoError(t, err)
	require.Equal(t, created.Properties, previewed)
	require.Empty(t, hub.Requests())
	hub.SetProof(natsproof.LayoutKey, digest)
	same, err := update(created.Properties, false)
	require.NoError(t, err)
	require.Equal(t, created.Properties, same)
	require.NotEmpty(t, hub.Requests())
	require.Zero(t, hub.Jobs())

	hub.Roll(text, 0)
	hub.Give(2, strings.Replace(text, "accounts {\n", "accounts {\n  EXAMPLE_NEW {}\n", 1))
	_, err = update(created.Properties, false)
	require.ErrorContains(t, err, "EXAMPLE_NEW")
	accountgatetest.RequireNoPrivate(t, err.Error())
	require.Equal(t, 1, hub.Jobs())
	hub.Give(2, text)
	hub.SetProof(natsproof.LayoutKey, digest)
	later, err := update(created.Properties, false)
	require.NoError(t, err)
	require.Equal(t, 1, hub.Jobs())
	require.NotEqual(t, created.Properties, later)
	_, err = update(later, false)
	require.NoError(t, err)
	require.Zero(t, hub.Jobs())
}

// A preview in which the hub's file or the hash of the stores' Job is not known yet passes the check, and an input of another form does
// not. The schema keeps the kubeconfig secret.
func TestAccountGateCompareChecksItsInputs(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.Start(t), censusServer(t)
	stores := func(hash property.Value) property.Value {
		return property.New(property.NewMap(map[string]property.Value{"namespace": property.New("example"), "name": property.New("example"), "hash": hash}))
	}
	for _, row := range []struct {
		input string
		value property.Value
		fails bool
	}{
		{"accounts", property.New("none"), false},
		{"accounts", property.New(property.Computed), false},
		{"accounts", property.New("example"), true},
		{"fileConfigMapName", property.New(property.Computed), false},
		{"fileConfigMapName", property.New(""), true},
		{"rollPartition", property.New(-1.0), true},
		{"storesJob", stores(property.New("example")), false},
		{"storesJob", stores(property.New(property.Computed)), false},
		{"storesJob", property.New(property.Computed), false},
		{"storesJob", stores(property.New("")), true},
	} {
		checked, err := server.Check(p.CheckRequest{Urn: accountGateURN, Inputs: accountGateInputs(hub, hub.File(accountgatetest.Accounts)).Set(row.input, row.value)})
		require.NoError(t, err)
		if !row.fails {
			require.Empty(t, checked.Failures)
			continue
		}
		require.Len(t, checked.Failures, 1)
		require.Equal(t, row.input, checked.Failures[0].Property)
	}
	require.Empty(t, hub.Requests())
	gate, found := servedSchema(t).Resources["envoy-infra:index:AccountGate"]
	require.True(t, found)
	require.True(t, gate.InputProperties["kubeconfig"].Secret)
	require.ElementsMatch(t, []string{"kubeconfig", "namespace", "statefulSetName", "serviceName", "accounts", "fileConfigMapName", "compareJob"}, gate.RequiredInputs)
}
