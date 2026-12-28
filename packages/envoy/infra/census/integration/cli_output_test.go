//go:build censusautomation

package integration_test

import (
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/census"
	"github.com/sjawhar/envoy/infra/internal/censusfixturetest"
	"github.com/sjawhar/envoy/infra/provider"
)

var update = flag.Bool("update", false, "rewrite census/testdata/cli-envelopes from the CLI's outputs")

const (
	gateURN       resource.URN = "urn:pulumi:test::census-integration::envoy-infra:index:CensusGate::cli-output"
	fixedLookback              = "2000000000"
)

var (
	fixedInstant = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rfc3339      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

func gateServer(t *testing.T) integration.Server {
	t.Helper()
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	rule := ""
	for _, entry := range fixture.Env() {
		if value, found := strings.CutPrefix(entry, "ENVOY_TEST_HUB_RULE="); found {
			rule = value
		}
	}
	require.NotEmpty(t, rule, "the fixture gives the CLI no hub rule")
	require.JSONEq(t, rule, os.Getenv("ENVOY_TEST_HUB_RULE"), "the in-process gate judges under the hub rule the fixture gives the CLI")
	prov, err := provider.New()
	require.NoError(t, err)
	server, err := integration.NewServer(t.Context(), "envoy-infra", semver.MustParse("0.0.1"), integration.WithProvider(prov))
	require.NoError(t, err)
	return server
}

func requireCLIOutputConsumers(t *testing.T, gate integration.Server, row string, stdout []byte, reason censusReason) {
	t.Helper()
	identities := func(values ...string) property.Value {
		items := make([]property.Value, len(values))
		for index, value := range values {
			items[index] = property.New(value)
		}
		return property.New(property.NewArray(items))
	}
	inputs := property.NewMap(map[string]property.Value{
		"source": property.New("output"), "dropKinds": identities("dispatch"), "dropUsers": identities("members"),
		"censusOutput": property.New(string(stdout)), "runId": property.New(runID), "attempt": property.New(attempt), "commit": property.New(commit),
	})
	_, created := gate.Create(p.CreateRequest{Urn: gateURN, Properties: inputs})
	_, updated := gate.Update(p.UpdateRequest{ID: "cli-output", Urn: gateURN, State: inputs.Delete("censusOutput"), Inputs: inputs, OldInputs: inputs})
	for _, err := range []error{created, updated} {
		if reason.Code == "" {
			assert.NoError(t, err, "the gate refused the CLI's reading %s", stdout)
		} else {
			assert.ErrorContains(t, err, reason.Code+": "+reason.Message, "the gate judged the CLI's no-reading %s", stdout)
		}
	}
	assertVector(t, vectorName(row), stdout)
	if t.Failed() {
		t.FailNow()
	}
}

func vectorName(row string) string {
	var name strings.Builder
	for _, r := range strings.ToLower(row) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			name.WriteRune(r)
		case r == ' ' || r == '-':
			name.WriteByte('-')
		}
	}
	return name.String()
}

func assertVector(t *testing.T, name string, stdout []byte) {
	t.Helper()
	normalised, err := normalisedEnvelope(string(stdout))
	if !assert.NoError(t, err, "the CLI's output is no census envelope: %s", stdout) {
		return
	}
	path := filepath.Join("..", "testdata", "cli-envelopes", name+".json")
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(normalised), 0o644))
		return
	}
	golden, err := os.ReadFile(path)
	if !assert.NoError(t, err, "the vector %s is missing; the normalised envelope is\n%s", path, normalised) {
		return
	}
	assert.Equal(t, string(golden), normalised, "the CLI's normalised envelope differs from %s; it is\n%s", path, normalised)
}

func normalisedEnvelope(output string) (string, error) {
	provenance, result, err := census.DecodeEnvelope(output)
	if err != nil {
		return "", err
	}
	offset := fixedInstant.Sub(t0)
	shift := func(text string) string {
		return rfc3339.ReplaceAllStringFunc(text, func(found string) string {
			at, err := time.Parse(time.RFC3339Nano, found)
			if err != nil {
				return found
			}
			return at.Add(offset).UTC().Format(time.RFC3339Nano)
		})
	}
	if result.NoReading != nil {
		result.NoReading.Message = shift(result.NoReading.Message)
	}
	if reading := result.Reading; reading != nil {
		reading.StartedAt, reading.FinishedAt, reading.GuardLookbackNanos = shift(reading.StartedAt), shift(reading.FinishedAt), fixedLookback
		for i := range reading.Servers {
			server := &reading.Servers[i]
			for _, varz := range []*census.Varz{server.VarzBefore, server.VarzAfter} {
				if varz != nil {
					varz.Now, varz.Start, varz.ConfigLoadTime = shift(varz.Now), shift(varz.Start), shift(varz.ConfigLoadTime)
				}
			}
			server.ClosedWindow.Since = shift(server.ClosedWindow.Since)
			for j := range server.Connections {
				connection := &server.Connections[j]
				connection.Start, connection.Stop = shift(connection.Start), shift(connection.Stop)
			}
		}
	}
	return census.EncodeEnvelope(provenance, result)
}

func legionPlanted539() {
	x := 539
	x = x // planted 539
	_ = x
}
