//go:build hubruletest

package provider_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
)

func TestCensusGateBindsExternalReadingToRunAttemptCommit(t *testing.T) {
	server := censusServer(t)
	for _, row := range []struct {
		name                   string
		runID, attempt, commit string
		reading                map[string]any
		want                   string
	}{
		{"current reading", "9007199254740993", "2", censusCommit, censusLiteralReading(nil), ""},
		{"unlisted version with a listed commit", "9007199254740993", "2", censusCommit, censusReadingAtBuild("9.99.0", "abc1234"), "server_build"},
		{"different run", "9007199254740992", "2", censusCommit, censusLiteralReading(nil), "runId"},
		{"earlier attempt", "9007199254740993", "1", censusCommit, censusLiteralReading(nil), "attempt"},
		{"different commit", "9007199254740993", "2", strings.Repeat("b", 40), censusLiteralReading(nil), "commit"},
		{"open callout kind", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("auth-service", "", "daemon", "open", "")}), "daemon"},
		{"open static user", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("static-user", "dispatch", "", "open", "")}), "dispatch"},
		{"open session members", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("session-user", "members", "", "open", "")}), "members"},
		{"literal non-nkey user", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("static-user", "members", "", "open", "")}), "members"},
		{"callout closed in guarded minute", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("auth-service", "", "daemon", "closed", "2026-12-01T11:56:30Z")}), "daemon"},
		{"session closed during job", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("session-user", "members", "", "closed", "2026-12-01T11:59:00Z")}), "members"},
		{"static closed at inclusive cutoff", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("static-user", "dispatch", "", "closed", "2026-12-01T11:56:00Z")}), "dispatch"},
		{"older than full lookback", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("session-user", "members", "", "closed", "2026-12-01T11:55:59.999999999Z")}), ""},
		{"callout closed before the guarded window", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("auth-service", "", "daemon", "closed", "2026-12-01T11:55:59.999999999Z")}), ""},
		{"lookback subtracts collection time", "9007199254740993", "2", censusCommit, censusLiteralReading([]map[string]any{censusLiteralConnection("auth-service", "", "daemon", "closed", "2026-12-01T11:57:00Z")}), "daemon"},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := censusOutputInputs(censusLiteralEnvelope(t, row.reading, nil, row.runID, row.attempt, row.commit))
			created, createErr := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: inputs})
			updated, updateErr := server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: censusState(inputs), Inputs: inputs, OldInputs: inputs})
			if row.want == "" {
				require.NoError(t, createErr)
				require.NoError(t, updateErr)
				require.Equal(t, "drop-members", created.ID)
				assertCensusState(t, created.Properties)
				assertCensusState(t, updated.Properties)
				return
			}
			require.ErrorContains(t, createErr, row.want)
			require.ErrorContains(t, updateErr, row.want)
			if row.want == "daemon" || row.want == "dispatch" || row.want == "members" {
				for _, fact := range []string{"envoy-nats-0", "9007199254740993", row.want} {
					require.Contains(t, updateErr.Error(), fact)
				}
			}
		})
	}
	t.Run("complete reading", func(t *testing.T) {
		_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit))})
		require.NoError(t, err)
	})
	for _, field := range []string{"guardLookbackNanos", "servers", "startedAt", "finishedAt"} {
		t.Run("partial reading missing "+field, func(t *testing.T) {
			reading := censusLiteralReading(nil)
			delete(reading, field)
			_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: censusOutputInputs(censusLiteralEnvelope(t, reading, nil, "9007199254740993", "2", censusCommit))})
			require.ErrorContains(t, err, "census_output: censusOutput is not a valid census envelope")
		})
	}
	for _, field := range []string{"runId", "attempt", "commit"} {
		t.Run("real update requires "+field, func(t *testing.T) {
			inputs := censusOutputInputs(censusLiteralEnvelope(t, censusLiteralReading(nil), nil, "9007199254740993", "2", censusCommit)).Delete(field)
			_, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: inputs})
			require.ErrorContains(t, err, field)
			_, err = server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: censusState(inputs), Inputs: inputs, OldInputs: inputs})
			require.ErrorContains(t, err, field)
		})
	}
}

func censusReadingAtBuild(version, commit string) map[string]any {
	reading := censusLiteralReading(nil)
	server := reading["servers"].([]any)[0].(map[string]any)
	for _, key := range []string{"varzBefore", "varzAfter"} {
		server[key].(map[string]any)["version"] = version
		server[key].(map[string]any)["gitCommit"] = commit
	}
	return reading
}

func censusFixtureEnv(extra ...[]string) []string {
	env := map[string]string{}
	for _, values := range append([][]string{os.Environ()}, extra...) {
		for _, value := range values {
			key, text, found := strings.Cut(value, "=")
			if found {
				env[key] = text
			}
		}
	}
	keys := slices.Sorted(maps.Keys(env))
	values := make([]string, 0, len(keys))
	for _, key := range keys {
		values = append(values, key+"="+env[key])
	}
	return values
}

func censusFixtureLive(fixture *censusfixturetest.Fixture) map[string]string {
	return map[string]string{
		"kubeconfig": fixture.Kubeconfig, "hubNamespace": "hub", "censusNamespace": "census",
		"statefulSetName": "hub", "brokerUrl": fixture.BrokerURL, "credentialsFile": fixture.CredentialsFile,
		"readerServiceAccount": fixture.ReaderServiceAccount, "brokerAudience": fixture.BrokerAudience,
	}
}

func TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs(t *testing.T) {
	if config := os.Getenv("ENVOY_TEST_CENSUS_GATE_CHILD"); config != "" {
		var fields map[string]string
		require.NoError(t, json.Unmarshal([]byte(config), &fields))
		live := map[string]property.Value{}
		for key, value := range fields {
			live[key] = property.New(value).WithSecret(key == "kubeconfig")
		}
		inputs := property.NewMap(map[string]property.Value{
			"source": property.New("live"), "live": property.New(property.NewMap(live)),
			"dropKinds": censusStrings("daemon"), "dropUsers": censusStrings("dispatch", "members"),
		})
		server := censusServer(t)
		checked, err := server.Check(p.CheckRequest{Urn: censusGateURN, Inputs: inputs})
		require.NoError(t, err)
		require.Empty(t, checked.Failures)
		state := censusState(checked.Inputs)
		for range 2 {
			diff, err := server.Diff(p.DiffRequest{ID: "drop-members", Urn: censusGateURN, State: state, Inputs: checked.Inputs, OldInputs: checked.Inputs})
			require.NoError(t, err)
			require.True(t, diff.HasChanges)
			require.False(t, diff.DeleteBeforeReplace)
			for _, detail := range diff.DetailedDiff {
				require.NotContains(t, string(detail.Kind), "replace")
			}
		}
		if os.Getenv("ENVOY_TEST_CENSUS_GATE_OPERATION") == "create" {
			created, err := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: checked.Inputs})
			require.NoError(t, err)
			require.Equal(t, "drop-members", created.ID)
			assertCensusState(t, created.Properties)
			return
		}
		updated, err := server.Update(p.UpdateRequest{ID: "drop-members", Urn: censusGateURN, State: state, Inputs: checked.Inputs, OldInputs: checked.Inputs})
		if want := os.Getenv("ENVOY_TEST_CENSUS_GATE_WANT"); want != "" {
			require.ErrorContains(t, err, want)
			if want == "daemon" || want == "dispatch" || want == "members" {
				require.Contains(t, err.Error(), "9007199254740993")
				require.Contains(t, err.Error(), "hub-2")
			}
			return
		}
		require.NoError(t, err)
		assertCensusState(t, updated.Properties)
		require.NoError(t, server.Delete(p.DeleteRequest{ID: "drop-members", Urn: censusGateURN, Properties: updated.Properties, OldInputs: checked.Inputs}))
		return
	}
	run := func(t *testing.T, fixture *censusfixturetest.Fixture, operation, want string) {
		t.Helper()
		config, err := json.Marshal(censusFixtureLive(fixture))
		require.NoError(t, err)
		binary, err := os.Executable()
		require.NoError(t, err)
		command := exec.CommandContext(t.Context(), binary, "-test.run=^TestCensusGateRunsOnlyOnUpdateAndAlwaysDiffs$", "-test.count=1")
		command.Env = censusFixtureEnv(fixture.Env(), []string{
			"ENVOY_TEST_CENSUS_GATE_CHILD=" + string(config), "ENVOY_TEST_CENSUS_GATE_OPERATION=" + operation, "ENVOY_TEST_CENSUS_GATE_WANT=" + want,
		})
		output, err := command.CombinedOutput()
		require.NoError(t, err, "%s", output)
	}
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	t.Run("create", func(t *testing.T) {
		run(t, fixture, "create", "")
		require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, HoldReads: 2, Deletes: 1}, fixture.Effects())
	})
	for _, row := range []struct {
		name       string
		connection map[string]any
	}{
		{"daemon", censusLiteralConnection("auth-service", "", "daemon", "open", "")},
		{"dispatch", censusLiteralConnection("static-user", "dispatch", "", "open", "")},
		{"members", censusLiteralConnection("session-user", "members", "", "open", "")},
	} {
		t.Run(row.name, func(t *testing.T) {
			connections, err := json.Marshal([]map[string]any{row.connection})
			require.NoError(t, err)
			require.NoError(t, fixture.SetConnectionsJSON(connections))
			before := fixture.Effects()
			run(t, fixture, "update", row.name)
			require.Equal(t, before.Jobs+1, fixture.Effects().Jobs)
			require.NoError(t, fixture.SetConnectionsJSON(json.RawMessage(`[]`)))
			run(t, fixture, "update", "")
			after := fixture.Effects()
			require.Equal(t, before.Jobs+2, after.Jobs)
			require.Equal(t, before.Mints+4, after.Mints)
			require.Equal(t, before.HoldReads+4, after.HoldReads)
			require.Equal(t, before.Deletes+2, after.Deletes)
		})
	}
	for _, row := range []struct {
		name, want string
		during     func(*censusfixturetest.Fixture)
	}{
		{"layout hold set during the job", "layout_hold", func(fixture *censusfixturetest.Fixture) {
			fixture.SetLayoutDuringJob(map[string]string{"step": "none", "hold": "backup"})
		}},
		{"layout hold set and cleared during the job", "layout_changed", func(fixture *censusfixturetest.Fixture) {
			fixture.SetLayoutDuringJob(map[string]string{"step": "none", "hold": "backup"}, map[string]string{"step": "none"})
		}},
		{"broker hold prepared and released during the job", "hold_changed", func(fixture *censusfixturetest.Fixture) {
			fixture.SetHoldDuringJob(200, censusHoldRow(3, "released", "2026-12-01T11:58:30Z", "2026-12-01T12:00:00Z"))
		}},
		{"broker hold unchanged during the job", "", func(fixture *censusfixturetest.Fixture) {
			fixture.SetHoldDuringJob(200, censusHoldRow(1, "released", "2026-12-01T11:58:30Z", "2026-12-01T12:00:00Z"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			held, err := censusfixturetest.New(t.TempDir())
			require.NoError(t, err)
			defer held.Close()
			row.during(held)
			run(t, held, "update", row.want)
			require.Equal(t, 1, held.Effects().Jobs)
			require.Equal(t, 1, held.Effects().Deletes)
			wantReads := 2
			if row.want == "layout_hold" {
				wantReads = 1
			}
			require.Equal(t, wantReads, held.Effects().HoldReads, "only the required safety reads, no hold poll")
			if row.want == "hold_changed" {
				require.Equal(t, []censusfixturetest.HoldEvent{
					{Generation: 1, Phase: "released", Read: true},
					{Job: "job-1", Generation: 2, Phase: "prepare"},
					{Job: "job-1", Generation: 3, Phase: "released"},
					{Job: "job-1", Generation: 3, Phase: "released", Read: true},
				}, held.HoldEvents())
			}
		})
	}
}

func censusHoldRow(generation int, phase, updated, now string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"gen":%d,"phase":%q,"hold_id":"backup","reason":"backup","updated_at":%q,"updated_by":"backup","signed_at":%q,"sig":"fixture-verified-by-route","now":%q,"effective_phase":%q,"effective_reason":"","effective_at":%q}`, generation, phase, updated, updated, now, phase, updated))
}
