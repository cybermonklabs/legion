package provider_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"

	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/provider"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const accountGateURN resource.URN = "urn:pulumi:test::example::envoy-infra:index:AccountGate::accounts"

var (
	_ infer.CustomResource[provider.AccountGateInputs, provider.AccountGateState] = (*provider.AccountGate)(nil)
	_ infer.CustomCheck[provider.AccountGateInputs]                               = (*provider.AccountGate)(nil)
	_ infer.CustomDiff[provider.AccountGateInputs, provider.AccountGateState]     = (*provider.AccountGate)(nil)
	_ infer.CustomUpdate[provider.AccountGateInputs, provider.AccountGateState]   = (*provider.AccountGate)(nil)
)

func object(values map[string]property.Value) property.Value {
	return property.New(property.NewMap(values))
}

func accountGateStores(hash property.Value) property.Value {
	return accountGateStoresOf(property.New(accountgatetest.StoresImage), hash)
}

func accountGateStoresOf(image, hash property.Value) property.Value {
	job := accountgatetest.StoresJob("")
	return object(map[string]property.Value{"namespace": property.New(job.Namespace), "name": property.New(job.Name), "image": image, "hash": hash})
}

func accountGateStoresWithoutImage(hash property.Value) property.Value {
	return property.New(accountGateStores(hash).AsMap().Delete("image"))
}

func accountGateInputs(kubeconfig, accounts, file string) property.Map {
	return property.NewMap(map[string]property.Value{
		"kubeconfig": property.New(kubeconfig).WithSecret(true), "namespace": property.New(accountgatetest.Namespace),
		"statefulSetName": property.New(accountgatetest.StatefulSet), "serviceName": property.New(accountgatetest.Service),
		"accounts": property.New(accounts), "fileConfigMapName": property.New(file), "rollPartition": property.New(0.0),
		"compareJob": accountGateCompareJob(property.New(accountgatetest.Image), property.New("label")),
	})
}

func accountGateCompareJob(image, label property.Value) property.Value {
	return object(map[string]property.Value{
		"namespace": property.New(accountgatetest.JobNamespace), "serviceAccountName": property.New(accountgatetest.JobAccount),
		"image": image, "podLabels": object(map[string]property.Value{"example": label}),
	})
}

// A preview of the first deploy and of a later one asks the cluster nothing. An update always asks, and
// compares only where something changed. One that fails gives no new state, so the next one compares. The state
// keeps the Job that makes stores: a way back to one that has succeeded is compared for.
func TestAccountGateCompareAsksInAnUpdateAndNeverInAPreview(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.Start(t), censusServer(t)
	text := hub.File(accountgatetest.Accounts)
	digest := hub.Digest(text)
	checked, err := server.Check(p.CheckRequest{Urn: accountGateURN, Inputs: accountGateInputs(hub.Kubeconfig, digest, hub.FileConfigMap(text)).Set("chartValuesHash", property.New(hub.ChartValues(text)))})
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
	later, err = update(later, false)
	require.NoError(t, err)
	require.Zero(t, hub.Jobs())

	hub.MakeStores(accountgatetest.StoresJob("first"), batchv1.JobComplete)
	for _, row := range []struct {
		hash string
		jobs int
	}{{"first", 1}, {"first", 0}, {"second", 1}, {"first", 1}, {"first", 0}} {
		inputs = inputs.Set("storesJob", accountGateStores(property.New(row.hash)))
		later, err = update(later, false)
		require.NoError(t, err)
		require.Equal(t, row.jobs, hub.Jobs(), row.hash)
	}

	inputs = inputs.Set("storesJob", accountGateStores(property.New("second")))
	_, err = update(later, false)
	require.NoError(t, err)
	inputs = inputs.Set("storesJob", accountGateStores(property.New("first")))
	hub.Jobs()
	later, err = update(later, false)
	require.NoError(t, err)
	require.Equal(t, 1, hub.Jobs(), "the state of an update that was killed is not saved")
	_, err = update(later, false)
	require.NoError(t, err)
	require.Zero(t, hub.Jobs())
}

// A stack that names the Job that makes its stores gets the look at the stores that this Job will make.
func TestAccountGateReadersOfAStoreToComeFailTheUpdate(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.Start(t), censusServer(t)
	text := hub.File(accountgatetest.Accounts)
	hub.AddReader("example-reader-of-project-7", "example-kept.machine-9")
	inputs := accountGateInputs(hub.Kubeconfig, hub.Digest(text), hub.FileConfigMap(text)).Set("chartValuesHash", property.New(hub.ChartValues(text)))
	created, err := server.Create(p.CreateRequest{Urn: accountGateURN, Properties: inputs})
	require.NoError(t, err)
	inputs = inputs.Set("storesJob", accountGateStores(property.New("example")))
	_, err = server.Update(p.UpdateRequest{ID: created.ID, Urn: accountGateURN, State: created.Properties, Inputs: inputs, OldInputs: inputs})
	require.ErrorContains(t, err, `store "EXAMPLE_KEPT" of account "EXAMPLE_USERS": 1`)
	accountgatetest.RequireNoPrivate(t, err.Error())
}

// A state that an earlier release wrote holds the Job that makes the stores without its image. A stack that gives
// the image now goes on from it, in a preview and in an update, and the update compares again.
func TestAccountGateReadersAreLookedForAfterAStateWithoutTheImage(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.Start(t), censusServer(t)
	text := hub.File(accountgatetest.Accounts)
	hub.MakeStores(accountgatetest.StoresJob("example"), batchv1.JobComplete)
	inputs := accountGateInputs(hub.Kubeconfig, hub.Digest(text), hub.FileConfigMap(text)).Set("chartValuesHash", property.New(hub.ChartValues(text))).Set("storesJob", accountGateStores(property.New("example")))
	created, err := server.Create(p.CreateRequest{Urn: accountGateURN, Properties: inputs})
	require.NoError(t, err)
	hub.Jobs()
	earlierInputs := inputs.Set("storesJob", accountGateStoresWithoutImage(property.New("example")))
	earlier := created.Properties.Set("storesJob", accountGateStoresWithoutImage(property.New("example")))

	diff, err := server.Diff(p.DiffRequest{ID: created.ID, Urn: accountGateURN, State: earlier, Inputs: inputs, OldInputs: earlierInputs})
	require.NoError(t, err)
	require.True(t, diff.HasChanges)
	previewed, err := server.Update(p.UpdateRequest{ID: created.ID, Urn: accountGateURN, State: earlier, Inputs: inputs, OldInputs: earlierInputs, DryRun: true})
	require.NoError(t, err)
	require.Equal(t, inputs.Get("storesJob"), previewed.Properties.Get("storesJob"))
	require.Zero(t, hub.Jobs())
	updated, err := server.Update(p.UpdateRequest{ID: created.ID, Urn: accountGateURN, State: earlier, Inputs: inputs, OldInputs: earlierInputs})
	require.NoError(t, err)
	require.Equal(t, 1, hub.Jobs())
	require.Equal(t, inputs.Get("storesJob"), updated.Properties.Get("storesJob"))
}

// A value that a preview does not know yet passes the check. An input of another form does not, and neither does
// a part that is wrong or missing beside one that is not known yet. The failure names the input in its reason, and
// no property, since Pulumi prints the value of one. The schema keeps the kubeconfig secret.
func TestAccountGateCompareChecksItsInputs(t *testing.T) {
	t.Parallel()
	kube, server := accountgatetest.NewKube(t), censusServer(t)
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
		{"chartValuesHash", property.New(property.Computed), false},
		{"chartValuesHash", property.New("example").WithSecret(true), true},
		{"rollPartition", property.New(-1.0), true},
		{"storesJob", accountGateStores(property.New("example")), false},
		{"storesJob", accountGateStores(property.New(property.Computed)), false},
		{"storesJob", property.New(property.Computed), false},
		{"storesJob", accountGateStores(property.New("")), true},
		{"storesJob", accountGateStoresOf(property.New("example.invalid/envoy:example"), property.New("example")), true},
		{"storesJob", accountGateStoresOf(property.New(property.Computed), property.New("example")), false},
		{"storesJob", accountGateStoresOf(property.New(property.Computed), property.New("")), true},
		{"storesJob", accountGateStoresWithoutImage(property.New("example")), true},
		{"storesJob", accountGateStoresWithoutImage(property.New(property.Computed)), true},
		{"compareJob", accountGateCompareJob(property.New(property.Computed), property.New("example")), false},
		{"compareJob", accountGateCompareJob(property.New("example.invalid/envoy:example"), property.New(property.Computed)), true},
	} {
		checked, err := server.Check(p.CheckRequest{Urn: accountGateURN, Inputs: accountGateInputs(kube.Kubeconfig, accountgate.NoAccounts, "example").Set(row.input, row.value)})
		require.NoError(t, err)
		if !row.fails {
			require.Empty(t, checked.Failures)
			continue
		}
		require.Len(t, checked.Failures, 1)
		require.Empty(t, checked.Failures[0].Property)
		require.Contains(t, checked.Failures[0].Reason, row.input)
	}
	require.Empty(t, kube.Requests())
	gate, found := servedSchema(t).Resources["envoy-infra:index:AccountGate"]
	require.True(t, found)
	require.True(t, gate.InputProperties["kubeconfig"].Secret)
	require.ElementsMatch(t, []string{"kubeconfig", "namespace", "statefulSetName", "serviceName", "accounts", "fileConfigMapName", "compareJob"}, gate.RequiredInputs)
}
