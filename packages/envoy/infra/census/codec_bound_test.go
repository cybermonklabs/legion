package census

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCensusEnvelopeDecodeHonorsExactExpandedLimit(t *testing.T) {
	reading := fixtureReading(t)
	raw, err := json.Marshal(reading)
	require.NoError(t, err)
	for _, extra := range []int{-1, 0, 1} {
		t.Run(fmt.Sprint(extra), func(t *testing.T) {
			var compressed bytes.Buffer
			writer := gzip.NewWriter(&compressed)
			_, err := writer.Write(raw)
			require.NoError(t, err)
			remaining := 64*1024*1024 - len(raw) + extra
			spaces := bytes.Repeat([]byte(" "), 1024*1024)
			for remaining > 0 {
				n := min(remaining, len(spaces))
				_, err := writer.Write(spaces[:n])
				require.NoError(t, err)
				remaining -= n
			}
			require.NoError(t, writer.Close())
			output := fmt.Sprintf(`{"schemaVersion":1,"runId":"1","attempt":"1","commit":"a","reading":{"encoding":"gzip+base64","data":%q},"reason":null}`, base64.StdEncoding.EncodeToString(compressed.Bytes()))
			_, result, err := DecodeEnvelope(output)
			if extra <= 0 {
				require.NoError(t, err)
				require.Equal(t, reading, *result.Reading)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestCensusBuildRequiresTheExactTeardownMember(t *testing.T) {
	for _, variant := range []string{"listed and marked", "unlisted version at the listed commit", "minimum", "patched without mark", "different member", "wrong commit", "missing commit", "higher release"} {
		t.Run(variant, func(t *testing.T) {
			reading := fixtureReading(t)
			rule := fixtureRule()
			switch variant {
			case "unlisted version at the listed commit":
				reading.Servers[0].VarzAfter.Version = "9.99.0"
				reading.Servers[0].VarzBefore.Version = "9.99.0"
			case "minimum":
				rule.Marks = nil
				rule.Minimum = "2.15.0"
			case "patched without mark":
				rule.Marks = nil
			case "different member":
				rule.Marks[0].Members = []string{"other-fix"}
			case "wrong commit":
				reading.Servers[0].VarzAfter.GitCommit = "def5678"
				reading.Servers[0].VarzBefore.GitCommit = "def5678"
			case "missing commit":
				reading.Servers[0].VarzAfter.GitCommit = ""
				reading.Servers[0].VarzBefore.GitCommit = ""
			case "higher release":
				rule.Minimum = "2.15.0"
				reading.Servers[0].VarzAfter.Version = "2.99.0"
				reading.Servers[0].VarzBefore.Version = "2.99.0"
			}
			reason := evaluate(reading, nil, nil, &rule)
			if variant == "listed and marked" {
				require.Nil(t, reason)
				return
			}
			require.NotNil(t, reason)
			require.Equal(t, ReasonServerBuild, reason.Code)
		})
	}
}

func TestAnEnvelopeOfAReleaseThatNamesNoHubStillDecodes(t *testing.T) {
	t.Parallel()
	reading := fixtureReading(t)
	reading.Hub = Hub{}
	encoded, err := EncodeEnvelope(Provenance{RunID: "1", Attempt: "1", Commit: strings.Repeat("a", 40)}, Success(reading))
	require.NoError(t, err)
	_, decoded, err := DecodeEnvelope(encoded)
	require.NoError(t, err)
	require.Equal(t, reading, *decoded.Reading)
}
