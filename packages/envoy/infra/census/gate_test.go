package census

import (
	"maps"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

var (
	_ infer.CustomResource[GateInputs, GateState] = (*Gate)(nil)
	_ infer.CustomCheck[GateInputs]               = (*Gate)(nil)
	_ infer.CustomDiff[GateInputs, GateState]     = (*Gate)(nil)
	_ infer.CustomUpdate[GateInputs, GateState]   = (*Gate)(nil)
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
		"runId": property.New("9007199254740993"), "attempt": property.New("2"), "commit": property.New(strings.Repeat("a", 40)),
	}
	maps.Copy(provenance, values)
	return provenance
}

func TestCensusGateCheckValidatesOnlyLocalBranchShape(t *testing.T) {
	gate := &Gate{}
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
		{"unknown source", gateCheckMap(map[string]property.Value{"source": property.New("given")}), "source"},
		{"no drop identities", gateCheckMap(nil).Delete("dropUsers"), "drop"},
		{"empty drop user", gateCheckMap(map[string]property.Value{"dropUsers": property.New(property.NewArray([]property.Value{property.New("")}))}), "dropUsers"},
		{"output refuses live branch", gateCheckMap(map[string]property.Value{"live": property.New(property.NewMap(map[string]property.Value{}))}), "live"},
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
			require.NotEmpty(t, checked.Failures)
			require.Contains(t, checked.Failures[0].Property, row.want)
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
	for field := range live.All {
		t.Run("live requires "+field, func(t *testing.T) {
			inputs := liveInputs.Set("live", property.New(live.Delete(field)))
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: inputs})
			require.NoError(t, err)
			require.NotEmpty(t, checked.Failures)
		})
		t.Run("live unknown "+field+" stays previewable", func(t *testing.T) {
			inputs := liveInputs.Set("live", property.New(live.Set(field, property.New(property.Computed))))
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: inputs})
			require.NoError(t, err)
			require.Empty(t, checked.Failures)
		})
	}
	for _, field := range []string{"censusOutput", "runId", "attempt", "commit"} {
		t.Run("live refuses output field "+field, func(t *testing.T) {
			checked, err := gate.Check(t.Context(), infer.CheckRequest{Name: "drop", NewInputs: liveInputs.Set(field, property.New(""))})
			require.NoError(t, err)
			require.NotEmpty(t, checked.Failures)
			require.Equal(t, field, checked.Failures[0].Property)
		})
	}
}

func TestCensusGatePreviewKeepsIdentityAndNoPayload(t *testing.T) {
	gate := &Gate{}
	commit := strings.Repeat("a", 40)
	for _, row := range []struct {
		name   string
		inputs GateInputs
	}{
		{"no provenance and output that is not JSON", GateInputs{Source: "output", DropUsers: []string{"members"}, CensusOutput: "not JSON"}},
		{"this run's provenance and no output", GateInputs{Source: "output", DropUsers: []string{"members"}, RunID: "9007199254740993", Attempt: "2", Commit: commit}},
		{"this run's provenance and output that is not JSON", GateInputs{Source: "output", DropUsers: []string{"members"}, CensusOutput: "not JSON", RunID: "9007199254740993", Attempt: "2", Commit: commit}},
	} {
		t.Run(row.name, func(t *testing.T) {
			created, err := gate.Create(t.Context(), infer.CreateRequest[GateInputs]{Name: "members-drop", Inputs: row.inputs, DryRun: true})
			require.NoError(t, err)
			require.Equal(t, "members-drop", created.ID)
			require.Equal(t, "output", created.Output.Source)
			require.Equal(t, []string{"members"}, created.Output.DropUsers)
			require.Equal(t, row.inputs.RunID, created.Output.RunID)
			updated, err := gate.Update(t.Context(), infer.UpdateRequest[GateInputs, GateState]{ID: created.ID, State: created.Output, Inputs: row.inputs, DryRun: true})
			require.NoError(t, err)
			require.Equal(t, created.Output, updated.Output)
			diff, err := gate.Diff(t.Context(), infer.DiffRequest[GateInputs, GateState]{ID: created.ID, State: created.Output, Inputs: row.inputs})
			require.NoError(t, err)
			require.True(t, diff.HasChanges)
			require.False(t, diff.DeleteBeforeReplace)
		})
	}
}
