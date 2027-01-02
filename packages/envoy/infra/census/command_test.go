package census

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func censusCommandArgs() []string {
	return []string{"read", "--kubeconfig", "/missing/kubeconfig", "--hub-namespace", "example-hub", "--census-namespace", "example-census",
		"--statefulset", "envoy-nats", "--broker-url", "https://broker.example", "--credentials-file", "/missing/credentials.json",
		"--reader-service-account", "reader@example.iam.gserviceaccount.com", "--broker-audience", "example-broker",
		"--run-id", "9007199254740993", "--attempt", "2", "--commit", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
}

func commandEnvelope(t *testing.T, output string) map[string]json.RawMessage {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(output))
	var envelope map[string]json.RawMessage
	require.NoError(t, decoder.Decode(&envelope), "%s", output)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF, "command emitted more than one envelope")
	require.Len(t, envelope, 6)
	for _, key := range []string{"schemaVersion", "runId", "attempt", "commit", "reading", "reason"} {
		require.Contains(t, envelope, key)
	}
	require.Equal(t, "1", string(envelope["schemaVersion"]))
	require.Equal(t, "null", string(envelope["reading"]))
	require.NotEqual(t, "null", string(envelope["reason"]))
	return envelope
}

func TestCensusCommandRejectsMissingOrAmbientInputs(t *testing.T) {
	for _, flag := range []string{"--kubeconfig", "--hub-namespace", "--census-namespace", "--statefulset", "--broker-url", "--credentials-file", "--reader-service-account", "--broker-audience", "--run-id", "--attempt", "--commit"} {
		t.Run(flag, func(t *testing.T) {
			args := censusCommandArgs()
			index := slices.Index(args, flag)
			args = slices.Delete(args, index, index+2)
			var stdout, stderr bytes.Buffer
			require.Zero(t, Command(t.Context(), args, &stdout, &stderr))
			envelope := commandEnvelope(t, stdout.String())
			var reason Reason
			require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
			require.Equal(t, ReasonInvalidInput, reason.Code)
			require.NotEmpty(t, reason.Message)
			for _, field := range []struct{ flag, json string }{{"--run-id", "runId"}, {"--attempt", "attempt"}, {"--commit", "commit"}} {
				if flag == field.flag {
					require.Equal(t, `""`, string(envelope[field.json]))
				}
			}
		})
	}
	for _, extra := range [][]string{
		{"--hold-id", "forbidden"}, {"--token", "token-canary"}, {"--operator"}, {"--job-name", "other"}, {"--timeout", "1s"}, {"--default-credentials"}, {"extra-word"},
	} {
		var stdout, stderr bytes.Buffer
		require.Zero(t, Command(t.Context(), append(censusCommandArgs(), extra...), &stdout, &stderr))
		envelope := commandEnvelope(t, stdout.String())
		var reason Reason
		require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
		require.Equal(t, ReasonInvalidInput, reason.Code)
		require.NotContains(t, stdout.String()+stderr.String(), "token-canary")
	}
}

func TestCensusCommandHelpAndMalformedArgumentsStillReportOneReason(t *testing.T) {
	for _, args := range [][]string{
		nil, {"--help"}, {"read", "--help"}, {"other"}, {"read", "--kubeconfig"},
		{"read", "--run-id", "not-decimal"}, {"read", "--attempt", "0"}, {"read", "--commit", "ABC123"},
	} {
		var stdout, stderr bytes.Buffer
		require.Zero(t, Command(t.Context(), args, &stdout, &stderr))
		commandEnvelope(t, stdout.String())
		if slices.Contains(args, "--help") {
			require.Contains(t, stderr.String(), "usage: envoy-infra census read")
		}
	}
	for _, field := range []struct{ flag, bad string }{
		{"--run-id", "not-decimal"}, {"--attempt", "0"}, {"--attempt", "-1"}, {"--commit", "ABC123"},
	} {
		args := censusCommandArgs()
		args[slices.Index(args, field.flag)+1] = field.bad
		var stdout, stderr bytes.Buffer
		require.Zero(t, Command(t.Context(), args, &stdout, &stderr))
		envelope := commandEnvelope(t, stdout.String())
		var reason Reason
		require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
		require.Equal(t, ReasonInvalidInput, reason.Code)
	}
}

func TestCensusCommandReadsInputsAfterAWholeCommitID(t *testing.T) {
	for _, row := range []struct {
		name, commit string
		code         ReasonCode
	}{
		{"SHA-1", strings.Repeat("a", 40), ReasonReadFailed},
		{"SHA-256", strings.Repeat("a", 64), ReasonReadFailed},
		{"short SHA-256", strings.Repeat("a", 63), ReasonInvalidInput},
		{"long SHA-256", strings.Repeat("a", 65), ReasonInvalidInput},
		{"uppercase SHA-256", strings.Repeat("A", 64), ReasonInvalidInput},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := censusCommandArgs()
			args[slices.Index(args, "--commit")+1] = row.commit
			args[slices.Index(args, "--kubeconfig")+1] = t.TempDir() + "/absent-kubeconfig"
			var stdout, stderr bytes.Buffer
			require.Zero(t, Command(t.Context(), args, &stdout, &stderr))
			envelope := commandEnvelope(t, stdout.String())
			require.Equal(t, `"`+row.commit+`"`, string(envelope["commit"]))
			var reason Reason
			require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
			require.Equal(t, row.code, reason.Code)
		})
	}
}

func TestProvenanceRefusalNamesTheFieldThatBreaksTheRule(t *testing.T) {
	run := Provenance{RunID: "9007199254740993", Attempt: "2", Commit: strings.Repeat("a", 40)}
	sha256Run := run
	sha256Run.Commit = strings.Repeat("a", 64)
	require.Nil(t, ProvenanceRefusal(run))
	require.Nil(t, ProvenanceRefusal(sha256Run))
	for _, row := range []struct {
		field, value string
	}{
		{"runId", ""},
		{"runId", "1x"},
		{"runId", "-1"},
		{"attempt", ""},
		{"attempt", "0"},
		{"attempt", "-1"},
		{"attempt", "2.0"},
		{"commit", ""},
		{"commit", "ABC123"},
		{"commit", strings.Repeat("A", 40)},
		{"commit", strings.Repeat("g", 40)},
		{"commit", strings.Repeat("a", 41)},
		{"commit", strings.Repeat("a", 63)},
		{"commit", strings.Repeat("a", 65)},
		{"commit", strings.Repeat("A", 64)},
		{"commit", strings.Repeat("g", 64)},
	} {
		t.Run(row.field+" "+row.value, func(t *testing.T) {
			provenance := run
			*map[string]*string{"runId": &provenance.RunID, "attempt": &provenance.Attempt, "commit": &provenance.Commit}[row.field] = row.value
			refusal := ProvenanceRefusal(provenance)
			require.NotNil(t, refusal)
			require.Equal(t, row.field, refusal.Field)
			require.Contains(t, refusal.Message, row.field)
		})
	}
}

type censusBrokenWriter struct{ short bool }

func (writer censusBrokenWriter) Write(data []byte) (int, error) {
	if writer.short {
		return len(data) - 1, nil
	}
	return 0, errors.New("broken output sink")
}

func TestCensusCommandBrokenOutputStillExitsZero(t *testing.T) {
	for _, writer := range []io.Writer{censusBrokenWriter{}, censusBrokenWriter{short: true}} {
		var stderr bytes.Buffer
		require.Zero(t, Command(t.Context(), []string{"read"}, writer, &stderr))
		require.Contains(t, stderr.String(), "stdout")
		require.NotEmpty(t, stderr.String())
	}
}
