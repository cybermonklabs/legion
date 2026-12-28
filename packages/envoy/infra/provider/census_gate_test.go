package provider_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/provider"
)

var (
	_ infer.CustomResource[provider.GateInputs, provider.GateState] = (*provider.Gate)(nil)
	_ infer.CustomCheck[provider.GateInputs]                        = (*provider.Gate)(nil)
	_ infer.CustomDiff[provider.GateInputs, provider.GateState]     = (*provider.Gate)(nil)
	_ infer.CustomUpdate[provider.GateInputs, provider.GateState]   = (*provider.Gate)(nil)
)

func gateCheckMap(values map[string]property.Value) property.Map {
	inputs := property.NewMap(map[string]property.Value{
		"source":    property.New("output"),
		"dropUsers": property.New(property.NewArray([]property.Value{property.New("members")})),
	})
	for key, value := range values {
		inputs = inputs.Set(key, value)
	}
	return inputs
}

func withProvenance(values map[string]property.Value) map[string]property.Value {
	provenance := map[string]property.Value{
		"runId": property.New("9007199254740993"), "attempt": property.New("2"), "commit": property.New(censusCommit),
	}
	maps.Copy(provenance, values)
	return provenance
}

func TestCensusGateCheckValidatesOnlyLocalBranchShape(t *testing.T) {
	gate := &provider.Gate{}
	for _, row := range []struct {
		name   string
		inputs property.Map
		want   string
	}{
		{"output preview without payload or provenance", gateCheckMap(nil), ""},
		{"output payload is not parsed", gateCheckMap(map[string]property.Value{"censusOutput": property.New("not JSON")}), ""},
		{"unknown output is not inspected", gateCheckMap(map[string]property.Value{"censusOutput": property.New(property.Computed)}), ""},
		{"output preview with this run's provenance and no payload", gateCheckMap(withProvenance(nil)), ""},
		{"output payload with this run's provenance is not parsed", gateCheckMap(withProvenance(map[string]property.Value{"censusOutput": property.New("not JSON")})), ""},
		{"unknown output with this run's provenance is not inspected", gateCheckMap(withProvenance(map[string]property.Value{"censusOutput": property.New(property.Computed)})), ""},
		{"unknown provenance is not inspected", gateCheckMap(withProvenance(map[string]property.Value{"runId": property.New(property.Computed)})), ""},
		{"null provenance is not inspected", gateCheckMap(withProvenance(map[string]property.Value{"attempt": property.New(property.Null)})), ""},
		{"unknown source", gateCheckMap(map[string]property.Value{"source": property.New(property.Computed), "dropUsers": property.New(property.NewArray(nil))}), ""},
		{"unknown drop list", gateCheckMap(map[string]property.Value{"dropUsers": property.New(property.Computed)}), ""},
		{"unknown drop user", gateCheckMap(map[string]property.Value{"dropUsers": property.New(property.NewArray([]property.Value{property.New(property.Computed)}))}), ""},
		{"source neither live nor output", gateCheckMap(map[string]property.Value{"source": property.New("given")}), "source"},
		{"no drop identities", gateCheckMap(nil).Delete("dropUsers"), "dropKinds"},
		{"empty drop user", gateCheckMap(map[string]property.Value{"dropUsers": property.New(property.NewArray([]property.Value{property.New("")}))}), "dropUsers"},
		{"output refuses live branch", gateCheckMap(map[string]property.Value{"live": property.New(property.NewMap(map[string]property.Value{}))}), "live"},
		{"output refuses unknown live branch", gateCheckMap(map[string]property.Value{"live": property.New(property.Computed)}), "live"},
		{"live requires its configuration", gateCheckMap(map[string]property.Value{"source": property.New("live")}), "live"},
		{"run is decimal text", gateCheckMap(map[string]property.Value{"runId": property.New("1x")}), "runId"},
		{"attempt must be positive", gateCheckMap(map[string]property.Value{"attempt": property.New("0")}), "attempt"},
		{"commit must be full lowercase", gateCheckMap(map[string]property.Value{"commit": property.New("ABC123")}), "commit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: row.inputs})
			require.NoError(t, err)
			if row.want == "" {
				require.Empty(t, checked.Failures)
				return
			}
			require.Len(t, checked.Failures, 1)
			require.Equal(t, row.want, checked.Failures[0].Property)
			require.Contains(t, checked.Failures[0].Reason, row.want)
		})
	}
	live := property.NewMap(map[string]property.Value{
		"kubeconfig":   property.New("not parsed until apply").WithSecret(true),
		"hubNamespace": property.New("hub"), "censusNamespace": property.New("census"), "statefulSetName": property.New("hub"),
		"brokerUrl": property.New("https://broker.example"), "credentialsFile": property.New("/not-opened/credentials.json"),
		"readerServiceAccount": property.New("reader@example.iam.gserviceaccount.com"), "brokerAudience": property.New("example-broker"),
	})
	liveInputs := gateCheckMap(map[string]property.Value{"source": property.New("live"), "live": property.New(live)})
	checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: liveInputs})
	require.NoError(t, err)
	require.Empty(t, checked.Failures)
	t.Run("live unknown stays previewable", func(t *testing.T) {
		checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: liveInputs.Set("live", property.New(property.Computed))})
		require.NoError(t, err)
		require.Empty(t, checked.Failures)
	})
	for field := range live.All {
		t.Run("live requires "+field, func(t *testing.T) {
			inputs := liveInputs.Set("live", property.New(live.Delete(field)))
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: inputs})
			require.NoError(t, err)
			require.NotEmpty(t, checked.Failures)
		})
		t.Run("live blank "+field, func(t *testing.T) {
			inputs := liveInputs.Set("live", property.New(live.Set(field, property.New(" "))))
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: inputs})
			require.NoError(t, err)
			require.Len(t, checked.Failures, 1)
			require.Equal(t, "live."+field, checked.Failures[0].Property)
		})
		t.Run("live unknown "+field+" stays previewable", func(t *testing.T) {
			inputs := liveInputs.Set("live", property.New(live.Set(field, property.New(property.Computed))))
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: inputs})
			require.NoError(t, err)
			require.Empty(t, checked.Failures)
		})
	}
	for _, field := range []string{"censusOutput", "runId", "attempt", "commit"} {
		for name, value := range map[string]property.Value{"empty": property.New(""), "unknown": property.New(property.Computed)} {
			t.Run("live refuses "+name+" output field "+field, func(t *testing.T) {
				checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: liveInputs.Set(field, value)})
				require.NoError(t, err)
				require.Len(t, checked.Failures, 1)
				require.Equal(t, field, checked.Failures[0].Property)
			})
		}
		t.Run("live takes null output field "+field, func(t *testing.T) {
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: liveInputs.Set(field, property.New(property.Null))})
			require.NoError(t, err)
			require.Empty(t, checked.Failures)
		})
	}
}

func TestCensusGatePreviewKeepsIdentityAndNoPayload(t *testing.T) {
	gate := &provider.Gate{}
	for _, row := range []struct {
		name   string
		inputs provider.GateInputs
	}{
		{"no provenance and output that is not JSON", provider.GateInputs{Source: "output", DropUsers: []string{"members"}, CensusOutput: "not JSON"}},
		{"this run's provenance and no output", provider.GateInputs{Source: "output", DropUsers: []string{"members"}, RunID: "9007199254740993", Attempt: "2", Commit: censusCommit}},
		{"this run's provenance and output that is not JSON", provider.GateInputs{Source: "output", DropUsers: []string{"members"}, CensusOutput: "not JSON", RunID: "9007199254740993", Attempt: "2", Commit: censusCommit}},
	} {
		t.Run(row.name, func(t *testing.T) {
			created, err := gate.Create(t.Context(), infer.CreateRequest[provider.GateInputs]{Name: "members-drop", Inputs: row.inputs, DryRun: true})
			require.NoError(t, err)
			require.Equal(t, "members-drop", created.ID)
			require.Equal(t, "output", created.Output.Source)
			require.Equal(t, []string{"members"}, created.Output.DropUsers)
			if row.inputs.RunID != "" {
				require.Equal(t, provider.GateState{Source: "output", DropUsers: []string{"members"}, RunID: row.inputs.RunID, Attempt: row.inputs.Attempt, Commit: row.inputs.Commit}, created.Output)
			}
			updated, err := gate.Update(t.Context(), infer.UpdateRequest[provider.GateInputs, provider.GateState]{ID: created.ID, State: created.Output, Inputs: row.inputs, DryRun: true})
			require.NoError(t, err)
			require.Equal(t, created.Output, updated.Output)
			diff, err := gate.Diff(t.Context(), infer.DiffRequest[provider.GateInputs, provider.GateState]{ID: created.ID, State: created.Output, Inputs: row.inputs})
			require.NoError(t, err)
			require.True(t, diff.HasChanges)
			require.False(t, diff.DeleteBeforeReplace)
		})
	}
}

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
	for _, row := range []struct {
		name   string
		inputs property.Map
	}{
		{"given, with this run's provenance and no output", censusOutputInputs("")},
		{"given, with this run's provenance and output that is not JSON", censusOutputInputs("not JSON")},
		{"given, with no provenance", censusOutputInputs("not JSON").Delete("runId", "attempt", "commit")},
		{"direct", property.NewMap(map[string]property.Value{"source": property.New("live"), "dropUsers": censusStrings("members"), "live": live})},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := censusServer(t)
			checked, err := server.Check(p.CheckRequest{Urn: censusGateURN, Inputs: row.inputs})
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
		})
	}
	require.Zero(t, requests.Load())
}

func TestCensusGateRefusesEveryExternalNoReading(t *testing.T) {
	server := censusServer(t)
	for _, code := range []string{
		"invalid_input", "read_failed", "running_census", "job_failed", "job_deadline", "hold_unreadable", "hold_active", "hold_changed", "hold_recent_release", "token_mint", "token_expiry", "census_output",
		"server_missing", "server_recent_change", "closed_recent", "closed_window", "server_build",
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
	for name, output := range map[string]string{"empty": "", "not JSON": "not JSON", "empty object": `{}`, "neither reading nor reason": `{"schemaVersion":1,"reading":null,"reason":null}`} {
		t.Run(name, func(t *testing.T) {
			_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(output)})
			require.ErrorContains(t, err, "census_output")
		})
	}
	t.Run("a reading of no server", func(t *testing.T) {
		reading := censusLiteralReading(nil)
		reading["servers"] = []any{}
		output := censusLiteralEnvelope(t, reading, nil, "9007199254740993", "2", censusCommit)
		_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(output)})
		require.ErrorContains(t, err, "server_missing")
	})
}

func TestCensusGateOfAReleaseBuildRefusesAnUnlistedBuild(t *testing.T) {
	unlisted := censusLiteralReading(nil)
	serverReading := unlisted["servers"].([]any)[0].(map[string]any)
	serverReading["varzBefore"].(map[string]any)["version"] = "9.99.0"
	serverReading["varzAfter"].(map[string]any)["version"] = "9.99.0"
	output := censusLiteralEnvelope(t, unlisted, nil, "9007199254740993", "2", censusCommit)
	_, err := censusServer(t).Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(output)})
	require.ErrorContains(t, err, "server_build", "the compiled listing marks no build, so a synthetic unlisted build must never pass")
	require.ErrorContains(t, err, "9.99.0")
}

func TestCensusGateKeepsAPlaintextKubeconfigSecretAndOutOfItsErrors(t *testing.T) {
	var requests atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requests.Add(1)
		http.Error(writer, "the fixture refuses every census read", http.StatusForbidden)
	}))
	defer api.Close()
	const canary = "plaintext-kubeconfig-canary"
	for _, row := range []struct {
		name, kubeconfig string
		reachesAPI       bool
	}{
		{"usable", "apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: " + api.URL + "\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: " + canary + "\n", true},
		{"naming a context it lacks", "apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: " + api.URL + "\ncurrent-context: " + canary + "\nusers:\n- name: fixture\n  user:\n    token: " + canary + "\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := requests.Load()
			live := property.New(property.NewMap(map[string]property.Value{
				"kubeconfig": property.New(row.kubeconfig), "hubNamespace": property.New("example-hub"),
				"censusNamespace": property.New("example-census"), "statefulSetName": property.New("envoy-nats"),
				"brokerUrl": property.New(api.URL), "credentialsFile": property.New("/does-not-exist/credentials.json"),
				"readerServiceAccount": property.New("reader@example.iam.gserviceaccount.com"), "brokerAudience": property.New("example-broker"),
			}))
			inputs := property.NewMap(map[string]property.Value{"source": property.New("live"), "dropUsers": censusStrings("members"), "live": live})
			server := censusServer(t)
			checked, err := server.Check(p.CheckRequest{Urn: censusGateURN, Inputs: inputs})
			require.NoError(t, err)
			require.Empty(t, checked.Failures)
			requireSecretKubeconfig(t, checked.Inputs, row.kubeconfig)
			created, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: checked.Inputs, DryRun: true})
			require.NoError(t, err)
			requireSecretKubeconfig(t, created.Properties, row.kubeconfig)
			updated, err := server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: created.Properties, Inputs: checked.Inputs, OldInputs: checked.Inputs, DryRun: true})
			require.NoError(t, err)
			requireSecretKubeconfig(t, updated.Properties, row.kubeconfig)
			_, err = server.Create(p.CreateRequest{Urn: censusGateURN, Properties: checked.Inputs})
			require.ErrorContains(t, err, "read_failed")
			require.NotContains(t, err.Error(), canary)
			_, err = server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: created.Properties, Inputs: checked.Inputs, OldInputs: checked.Inputs})
			require.ErrorContains(t, err, "read_failed")
			require.NotContains(t, err.Error(), canary)
			require.Equal(t, row.reachesAPI, requests.Load() > before, "whether the update read the API its kubeconfig names")
		})
	}
}

func requireSecretKubeconfig(t *testing.T, state property.Map, kubeconfig string) {
	t.Helper()
	live := state.Get("live")
	require.True(t, live.IsMap(), "state has no live object")
	stored := live.AsMap().Get("kubeconfig")
	require.Equal(t, kubeconfig, stored.AsString())
	require.True(t, live.Secret() || stored.Secret(), "a plaintext kubeconfig is not secret in the gate's state")
}
