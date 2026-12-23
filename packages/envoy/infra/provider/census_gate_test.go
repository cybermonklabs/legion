package provider_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestCensusGateServesAnInputOnlyPayloadAndSecretLiveObject(t *testing.T) {
	s := servedSchema(t)
	gate, found := s.Resources[censusGateToken]
	require.True(t, found, "served schema has no CensusGate")
	require.False(t, gate.IsComponent)
	require.ElementsMatch(t, []string{"source", "dropKinds", "dropUsers", "live", "censusOutput", "runId", "attempt", "commit"}, slices.Collect(maps.Keys(gate.InputProperties)))
	require.ElementsMatch(t, []string{"source"}, gate.RequiredInputs)
	require.ElementsMatch(t, []string{"source", "dropKinds", "dropUsers", "live", "runId", "attempt", "commit"}, slices.Collect(maps.Keys(gate.Properties)))
	for _, name := range []string{"source", "censusOutput", "runId", "attempt", "commit"} {
		require.Equal(t, "string", gate.InputProperties[name].Type, name)
	}
	for _, name := range []string{"dropKinds", "dropUsers"} {
		require.Equal(t, "array", gate.InputProperties[name].Type)
		require.Equal(t, "string", gate.InputProperties[name].Items.Type)
	}
	require.Equal(t, "#/types/envoy-infra:index:CensusLive", gate.InputProperties["live"].Ref)
	live := s.Types["envoy-infra:index:CensusLive"]
	require.ElementsMatch(t, []string{"kubeconfig", "hubNamespace", "censusNamespace", "statefulSetName", "brokerUrl", "credentialsFile", "readerServiceAccount", "brokerAudience"}, slices.Collect(maps.Keys(live.Properties)))
	require.ElementsMatch(t, slices.Collect(maps.Keys(live.Properties)), live.Required)
	require.True(t, live.Properties["kubeconfig"].Secret)
	for name, field := range live.Properties {
		require.Equal(t, "string", field.Type, name)
	}
}

func TestCensusGatePreviewsAndDiffReadNothing(t *testing.T) {
	var requests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		http.Error(writer, "preview must not read", http.StatusForbidden)
	}))
	defer api.Close()
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: " + api.URL + "\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: preview-secret-canary\n"
	live := property.New(property.NewMap(map[string]property.Value{
		"kubeconfig": property.New(kubeconfig).WithSecret(true), "hubNamespace": property.New("example-hub"),
		"censusNamespace": property.New("example-census"), "statefulSetName": property.New("envoy-nats"),
		"brokerUrl": property.New(api.URL), "credentialsFile": property.New("/does-not-exist/credentials.json"),
		"readerServiceAccount": property.New("reader@example.iam.gserviceaccount.com"), "brokerAudience": property.New("example-broker"),
	}))
	for _, inputs := range []property.Map{
		censusOutputInputs("not JSON").Delete("runId", "attempt", "commit"),
		property.NewMap(map[string]property.Value{"source": property.New("live"), "dropUsers": censusStrings("members"), "live": live}),
	} {
		server := censusServer(t)
		checked, err := server.Check(p.CheckRequest{Urn: censusGateURN, Inputs: inputs})
		require.NoError(t, err)
		require.Empty(t, checked.Failures)
		created, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: checked.Inputs, DryRun: true})
		require.NoError(t, err)
		assertCensusState(t, created.Properties)
		for range 2 {
			diff, err := server.Diff(p.DiffRequest{ID: "drop-members", Urn: censusGateURN, State: created.Properties, Inputs: checked.Inputs, OldInputs: checked.Inputs})
			require.NoError(t, err)
			require.True(t, diff.HasChanges)
			require.False(t, diff.DeleteBeforeReplace)
			for _, detail := range diff.DetailedDiff {
				require.NotContains(t, string(detail.Kind), "replace")
			}
			updated, err := server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: created.Properties, Inputs: checked.Inputs, OldInputs: checked.Inputs, DryRun: true})
			require.NoError(t, err)
			assertCensusState(t, updated.Properties)
		}
		require.NoError(t, server.Delete(p.DeleteRequest{ID: "drop-members", Urn: censusGateURN, Properties: created.Properties, OldInputs: checked.Inputs}))
	}
	require.Zero(t, requests.Load())
}

func TestCensusGateRefusesEveryExternalNoReading(t *testing.T) {
	server := censusServer(t)
	for _, code := range []string{
		"invalid_input", "read_failed", "running_census", "job_failed", "job_deadline", "layout_unreadable", "layout_hold", "layout_changed",
		"layout_recent_release", "hold_unreadable", "hold_active", "hold_changed", "hold_recent_release", "token_mint", "token_expiry", "census_output",
		"server_missing", "server_recent_change", "closed_recent", "closed_window", "server_build", "gate_changed",
	} {
		t.Run(code, func(t *testing.T) {
			output := censusLiteralEnvelope(t, nil, map[string]any{"code": code, "message": "fixture refused"}, "9007199254740993", "2", censusCommit)
			inputs := censusOutputInputs(output)
			_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: inputs})
			require.ErrorContains(t, err, code)
			_, err = server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: censusState(inputs), Inputs: inputs, OldInputs: inputs})
			require.ErrorContains(t, err, code)
		})
	}
	for _, output := range []string{"", "not JSON", `{}`, `{"schemaVersion":1,"reading":null,"reason":null}`} {
		_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(output)})
		require.Error(t, err)
	}
	unlisted := censusLiteralReading(nil)
	serverReading := unlisted["servers"].([]any)[0].(map[string]any)
	serverReading["varzBefore"].(map[string]any)["version"] = "9.99.0"
	serverReading["varzAfter"].(map[string]any)["version"] = "9.99.0"
	output := censusLiteralEnvelope(t, unlisted, nil, "9007199254740993", "2", censusCommit)
	_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(output)})
	require.ErrorContains(t, err, "server_build", "a synthetic unlisted build must never pass")
}
