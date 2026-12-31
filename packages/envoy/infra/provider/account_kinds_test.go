package provider_test

import (
	"strings"
	"testing"
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/infra/provider"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	accountKindsGateURN  resource.URN = "urn:pulumi:test::example::envoy-infra:index:AccountKindsGate::login"
	accountKindsShownURN resource.URN = "urn:pulumi:test::example::envoy-infra:index:AccountKindsShown::login"
	accountTimesLookURN  resource.URN = "urn:pulumi:test::example::envoy-infra:index:AccountTimesLook::hub"

	loginRecord = "login-" + accountgatetest.Program
)

var (
	_ infer.CustomResource[provider.AccountKindsGateInputs, provider.AccountKindsGateInputs] = (*provider.AccountKindsGate)(nil)
	_ infer.CustomCheck[provider.AccountKindsGateInputs]                                     = (*provider.AccountKindsGate)(nil)
	_ infer.CustomDiff[provider.AccountKindsGateInputs, provider.AccountKindsGateInputs]     = (*provider.AccountKindsGate)(nil)
	_ infer.CustomUpdate[provider.AccountKindsGateInputs, provider.AccountKindsGateInputs]   = (*provider.AccountKindsGate)(nil)
	_ infer.CustomDelete[provider.AccountKindsGateInputs]                                    = (*provider.AccountKindsGate)(nil)
	_ infer.CustomUpdate[provider.AccountKindsShownInputs, provider.AccountKindsShownInputs] = (*provider.AccountKindsShown)(nil)
	_ infer.CustomDiff[provider.AccountKindsShownInputs, provider.AccountKindsShownInputs]   = (*provider.AccountKindsShown)(nil)
	_ infer.CustomUpdate[provider.AccountTimesLookInputs, provider.AccountTimesLookInputs]   = (*provider.AccountTimesLook)(nil)
	_ infer.CustomDiff[provider.AccountTimesLookInputs, provider.AccountTimesLookInputs]     = (*provider.AccountTimesLook)(nil)
)

func accountLookInputs(kubeconfig string) property.Map {
	labels := map[string]property.Value{}
	for name, value := range accountgatetest.JobPodLabels {
		labels[name] = property.New(value)
	}
	return property.NewMap(map[string]property.Value{
		"kubeconfig": property.New(kubeconfig).WithSecret(true), "namespace": property.New(accountgatetest.Namespace),
		"statefulSetName": property.New(accountgatetest.StatefulSet), "serviceName": property.New(accountgatetest.Service),
		"job": object(map[string]property.Value{
			"namespace": property.New(accountgatetest.JobNamespace), "serviceAccountName": property.New(accountgatetest.JobAccount),
			"image": property.New(accountgatetest.Image), "podLabels": object(labels),
		}),
	})
}

func accountKindsInputs(kubeconfig, kinds string) property.Map {
	return accountLookInputs(kubeconfig).Set("program", property.New(accountgatetest.Program)).Set("kinds", property.New(kinds)).
		Set("offersNative", property.New(false)).Set("admitsSharedLogins", property.New(false)).Set("rolloutSeconds", property.New(60.0))
}

// A preview of the first deploy and of a later one asks the cluster nothing. Each update looks at the hub. One
// that is refused fails, and the record keeps what the last one let go. The end of the resource takes the
// record away.
func TestAccountGateKindsAskInAnUpdateAndNeverInAPreview(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.StartKinds(t), censusServer(t)
	hub.SetProof(natsproof.LayoutKey, hub.Digest(hub.File()))
	end := hub.Login(0, accountgatetest.Program, "", false)
	check := func(kinds string) property.Map {
		t.Helper()
		checked, err := server.Check(p.CheckRequest{Urn: accountKindsGateURN, Inputs: accountKindsInputs(hub.Kubeconfig, kinds)})
		require.NoError(t, err)
		require.Empty(t, checked.Failures)
		return checked.Inputs
	}
	inputs := check("jsread")
	hub.Requests()
	_, err := server.Create(p.CreateRequest{Urn: accountKindsGateURN, Properties: inputs, DryRun: true})
	require.NoError(t, err)
	require.Empty(t, hub.Requests())
	created, err := server.Create(p.CreateRequest{Urn: accountKindsGateURN, Properties: inputs})
	require.NoError(t, err)
	require.Equal(t, 1, hub.Looks())
	let := hub.Proofs(accountgatetest.Namespace)[loginRecord]
	require.Contains(t, let, `"kinds":"jsread"`)

	diff, err := server.Diff(p.DiffRequest{ID: created.ID, Urn: accountKindsGateURN, State: created.Properties, Inputs: inputs, OldInputs: inputs})
	require.NoError(t, err)
	require.True(t, diff.HasChanges)
	require.Empty(t, diff.DetailedDiff)
	other := inputs.Set("program", property.New("example-second"))
	diff, err = server.Diff(p.DiffRequest{ID: created.ID, Urn: accountKindsGateURN, State: created.Properties, Inputs: other, OldInputs: inputs})
	require.NoError(t, err)
	require.Equal(t, p.UpdateReplace, diff.DetailedDiff["program"].Kind)

	update := func(kinds string, dry bool) error {
		_, err := server.Update(p.UpdateRequest{ID: created.ID, Urn: accountKindsGateURN, State: created.Properties, Inputs: check(kinds), OldInputs: inputs, DryRun: dry})
		return err
	}
	hub.Requests()
	require.NoError(t, update("jsread topology", true))
	require.Empty(t, hub.Requests())
	err = update("jsread topology", false)
	require.ErrorContains(t, err, "One update takes one step of an order")
	accountgatetest.RequireNoPrivate(t, err.Error())
	require.Equal(t, let, hub.Proofs(accountgatetest.Namespace)[loginRecord])
	require.NoError(t, update("jsread", false))
	require.Equal(t, 2, hub.Looks())

	shown := accountLookInputs(hub.Kubeconfig).Set("program", property.New(accountgatetest.Program))
	hub.Login(1, accountgatetest.Program, "jsread", false)
	end()
	_, err = server.Create(p.CreateRequest{Urn: accountKindsShownURN, Properties: shown, DryRun: true})
	require.NoError(t, err)
	require.Zero(t, hub.Looks())
	_, err = server.Create(p.CreateRequest{Urn: accountKindsShownURN, Properties: shown})
	require.NoError(t, err)
	require.Contains(t, hub.Proofs(accountgatetest.Namespace)[loginRecord], `"shown":{"kinds":"jsread"`)

	require.NoError(t, server.Delete(p.DeleteRequest{ID: created.ID, Urn: accountKindsGateURN, Properties: created.Properties}))
	require.NotContains(t, hub.Proofs(accountgatetest.Namespace), loginRecord)
	require.Equal(t, "kept", hub.Proofs(accountgatetest.Namespace)["other"])
}

// The look before the hub writes down a time that a running copy shows, and asks nothing in a preview. The
// hub's own gate looks at the connections only for a stack that names its login programs.
func TestAccountGateKindsLookForTimesBeforeTheHub(t *testing.T) {
	t.Parallel()
	hub, server := accountgatetest.StartKinds(t), censusServer(t)
	text := hub.File()
	ahead := time.Now().Add(time.Hour).UTC().Truncate(time.Second).Format(time.RFC3339)
	end := hub.Login(0, accountgatetest.Program, "jsread@"+ahead, false)
	look := accountLookInputs(hub.Kubeconfig)
	hub.Requests()
	_, err := server.Create(p.CreateRequest{Urn: accountTimesLookURN, Properties: look, DryRun: true})
	require.NoError(t, err)
	require.Empty(t, hub.Requests())
	_, err = server.Create(p.CreateRequest{Urn: accountTimesLookURN, Properties: look})
	require.NoError(t, err)
	require.JSONEq(t, `[{"kind":"jsread","at":"`+ahead+`"}]`, hub.Proofs(accountgatetest.Namespace)["times-ahead"])

	gate := accountGateInputs(hub.Kubeconfig, hub.Digest(text), hub.FileConfigMap(text))
	created, err := server.Create(p.CreateRequest{Urn: accountGateURN, Properties: gate})
	require.NoError(t, err)
	require.Equal(t, 1, hub.Looks(), "the look of the times")
	named := gate.Set("loginPrograms", property.New(property.NewArray([]property.Value{property.New(accountgatetest.Program)})))
	_, err = server.Update(p.UpdateRequest{ID: created.ID, Urn: accountGateURN, State: created.Properties, Inputs: named, OldInputs: gate})
	require.NoError(t, err)
	require.Zero(t, hub.Looks(), "no update of the login program has asked yet, so no look can find the last step")
	require.Empty(t, hub.Proofs(accountgatetest.Namespace)[natsproof.ApartKey])

	all := strings.Join(natslayout.ChangingKinds(), " ")
	_, err = server.Create(p.CreateRequest{Urn: accountKindsGateURN, Properties: accountKindsInputs(hub.Kubeconfig, all)})
	require.ErrorContains(t, err, "was not the hash of the hub's file when this deploy began")
	hub.Login(1, accountgatetest.Program, all, false)
	end()
	_, err = server.Create(p.CreateRequest{Urn: accountKindsGateURN, Properties: accountKindsInputs(hub.Kubeconfig, all)})
	require.NoError(t, err)
	hub.Looks()
	_, err = server.Update(p.UpdateRequest{ID: created.ID, Urn: accountGateURN, State: created.Properties, Inputs: named, OldInputs: named})
	require.NoError(t, err)
	require.Equal(t, 1, hub.Looks(), "the look for the last step")
}

// An input of another form does not pass the check, and one that is not known yet does. The schema keeps each
// kubeconfig secret.
func TestAccountGateKindsCheckTheirInputs(t *testing.T) {
	t.Parallel()
	kube, server := accountgatetest.NewKube(t), censusServer(t)
	sessions := func(namespace, template string) property.Value {
		return object(map[string]property.Value{"namespace": property.New(namespace), "podTemplate": property.New(template)})
	}
	for _, row := range []struct {
		input string
		value property.Value
		fails bool
	}{
		{"kinds", property.New("session listener"), false},
		{"kinds", property.New(property.Computed), false},
		{"kinds", property.New("listener"), true},
		{"kinds", property.New("example"), true},
		{"program", property.New("Example Login"), true},
		{"rolloutSeconds", property.New(-1.0), true},
		{"newPathKinds", property.New(property.NewArray([]property.Value{property.New("dispatch")})), false},
		{"newPathKinds", property.New(property.NewArray([]property.Value{property.New("session")})), true},
		{"nativeSessionsJob", sessions("example", `{"spec":{"containers":[{"name":"count","image":"example"}]}}`), false},
		{"nativeSessionsJob", sessions("example", `{"spec":{}}`), true},
		{"nativeSessionsJob", sessions("example", `{"spec":{"example":1}}`), true},
		{"nativeSessionsJob", sessions("", `{"spec":{"containers":[{"name":"count","image":"example"}]}}`), true},
		{"job", object(map[string]property.Value{"namespace": property.New("example"), "serviceAccountName": property.New("example"), "image": property.New("example:latest")}), true},
	} {
		checked, err := server.Check(p.CheckRequest{Urn: accountKindsGateURN, Inputs: accountKindsInputs(kube.Kubeconfig, "").Set(row.input, row.value)})
		require.NoError(t, err)
		if !row.fails {
			require.Empty(t, checked.Failures, row.input)
			continue
		}
		require.Len(t, checked.Failures, 1, row.input)
		require.Equal(t, row.input, checked.Failures[0].Property)
	}
	require.Empty(t, kube.Requests())
	served := servedSchema(t)
	for name, required := range map[string][]string{
		"AccountKindsGate":  {"kubeconfig", "namespace", "statefulSetName", "serviceName", "job", "program", "kinds", "offersNative", "admitsSharedLogins"},
		"AccountKindsShown": {"kubeconfig", "namespace", "statefulSetName", "serviceName", "job", "program"},
		"AccountTimesLook":  {"kubeconfig", "namespace", "statefulSetName", "serviceName", "job"},
	} {
		resource, found := served.Resources["envoy-infra:index:"+name]
		require.True(t, found, name)
		require.True(t, resource.InputProperties["kubeconfig"].Secret, name)
		require.ElementsMatch(t, required, resource.RequiredInputs, name)
	}
}
