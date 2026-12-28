package provider_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const censusGateToken = "envoy-infra:index:CensusGate"
const censusCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const censusSessionKey = "UCJMKXFCWVNW2GWIMWLQ7TDNE2ZR57BZAF6YF4DHIXGILV2PLSCPFN3I"
const censusTestRule = `{"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}],"Marks":[{"Build":{"Version":"2.15.4","GitCommit":"abc1234"},"Members":["fix-closed-client-teardown"]}]}`

func censusLiteralReading(connections []map[string]any) map[string]any {
	if connections == nil {
		connections = []map[string]any{}
	}
	varz := map[string]any{
		"version": "2.15.4", "gitCommit": "abc1234", "now": "2026-12-01T12:00:00Z",
		"start": "2026-12-01T10:00:00Z", "configLoadTime": "2026-12-01T10:00:00Z", "configDigest": strings.Repeat("a", 64),
	}
	before := make(map[string]any, len(varz))
	for key, value := range varz {
		before[key] = value
	}
	before["now"] = "2026-12-01T11:57:00Z"
	return map[string]any{
		"startedAt": "2026-12-01T11:57:00Z", "finishedAt": "2026-12-01T12:00:00Z", "guardLookbackNanos": "180000000000",
		"servers": []any{map[string]any{
			"name": "envoy-nats-0", "id": "server-0", "varzBefore": before, "varzAfter": varz,
			"healthz":      map[string]any{"ok": true, "message": "ok"},
			"closedWindow": map[string]any{"complete": true, "since": "2026-12-01T10:00:00Z"}, "connections": connections,
		}},
	}
}

func censusLiteralConnection(class, user, kind, state, stop string) map[string]any {
	authorized := user
	if class == "session-user" || class == "static-user" && user == "dispatch" {
		authorized = censusSessionKey
	}
	if class == "auth-service" {
		authorized = kind + "/system:serviceaccount:example:daemon"
	}
	return map[string]any{
		"cid": "9007199254740993", "state": state, "authorizedUser": authorized, "class": class,
		"kind": kind, "user": user, "lang": "go", "type": "CLIENT",
		"start": "2026-12-01T10:30:00Z", "stop": stop, "reason": "",
	}
}

func censusLiteralEnvelope(t *testing.T, reading map[string]any, reason any, runID, attempt, commit string) string {
	t.Helper()
	var encoded any
	if reading != nil {
		payload, err := json.Marshal(reading)
		require.NoError(t, err)
		var compressed bytes.Buffer
		writer := gzip.NewWriter(&compressed)
		_, err = writer.Write(payload)
		require.NoError(t, err)
		require.NoError(t, writer.Close())
		encoded = map[string]any{"encoding": "gzip+base64", "data": base64.StdEncoding.EncodeToString(compressed.Bytes())}
	}
	output, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "runId": runID, "attempt": attempt, "commit": commit, "reading": encoded, "reason": reason,
	})
	require.NoError(t, err)
	return string(output) + "\n"
}
