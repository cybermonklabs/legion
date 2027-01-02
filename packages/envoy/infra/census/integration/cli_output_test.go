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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/census"
)

var update = flag.Bool("update", false, "rewrite census/testdata/cli-envelopes from the CLI's outputs")

const fixedLookback = "2000000000"

var (
	fixedInstant = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	rfc3339      = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
)

func requireCLIOutputDecodes(t *testing.T, row string, stdout []byte, reason censusReason) {
	t.Helper()
	provenance, result, err := census.DecodeEnvelope(string(stdout))
	require.NoError(t, err, "%s", stdout)
	assert.Equal(t, census.Provenance{RunID: runID, Attempt: attempt, Commit: commit}, provenance)
	if reason.Code == "" {
		assert.NotNil(t, result.Reading, "%s", stdout)
	} else {
		assert.Equal(t, census.Refused(census.ReasonCode(reason.Code), reason.Message), result)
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
