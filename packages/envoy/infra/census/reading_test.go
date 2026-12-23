package census

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/natsversion"
	"github.com/stretchr/testify/require"
)

func fixtureRule() natsversion.HubRule {
	build := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	return natsversion.HubRule{Patched: []natsversion.HubBuild{build}, Marks: []natsversion.HubBuildMark{{Build: build, Members: []string{"fix-closed-client-teardown"}}}}
}

func fixtureBody(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/machine.txt")
	require.NoError(t, err)
	return string(b)
}

func framed(body string) string {
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	_, _ = zw.Write([]byte(body))
	_ = zw.Close()
	return "census-gzip-base64 begin\n" + base64.StdEncoding.EncodeToString(compressed.Bytes()) + "\ncensus-gzip-base64 end lines=1\nverdict session-user FAIL\nverdict static-users FAIL\n"
}

func fixtureReading(t *testing.T) Reading {
	t.Helper()
	reading, _, err := parseLog(framed(fixtureBody(t)))
	require.NoError(t, err)
	reading.GuardLookbackNanos = "2000000000"
	return reading
}

func TestCensusLogPreservesAuthorizedIdentityAndRejectsPartialEvidence(t *testing.T) {
	body := fixtureBody(t)
	reading := fixtureReading(t)
	legacy, err := os.ReadFile("testdata/legacy-capture.txt")
	require.NoError(t, err)
	require.Equal(t, "9007199254740993", reading.Servers[0].Connections[0].CID)
	require.Equal(t, "daemon", reading.Servers[0].Connections[0].Kind)
	require.Equal(t, "members", reading.Servers[0].Connections[1].User)
	require.Equal(t, "websocket", reading.Servers[0].Connections[1].Type)
	require.Equal(t, "no-user", reading.Servers[0].Connections[4].Class)
	for name, log := range map[string]string{
		"legacy has no machine record": string(legacy),
		"missing begin":                strings.TrimPrefix(framed(body), "census-gzip-base64 begin\n"),
		"line count":                   strings.Replace(framed(body), "lines=1", "lines=2", 1),
		"bad base64":                   "census-gzip-base64 begin\n!\ncensus-gzip-base64 end lines=1\nverdict session-user PASS\nverdict static-users PASS\n",
		"not gzip":                     "census-gzip-base64 begin\ne30=\ncensus-gzip-base64 end lines=1\nverdict session-user PASS\nverdict static-users PASS\n",
		"two records":                  framed(body + strings.Split(body, "\n")[1] + "\n"),
		"trailing JSON":                framed(strings.Replace(body, "\"unknown\":[]}", "\"unknown\":[]} {}", 1)),
		"missing required field":       framed(strings.Replace(body, "\"lang\":\"go\",", "", 1)),
		"duplicate required field":     framed(strings.Replace(body, "\"schemaVersion\":1", "\"schemaVersion\":1,\"schemaVersion\":1", 1)),
		"unknown evidence":             framed(strings.Replace(body, "\"unknown\":[]", "\"unknown\":[\"hub: uncounted server\"]", 1)),
		"unknown verdict":              strings.Replace(framed(body), "verdict static-users FAIL\n", "verdict static-users UNKNOWN\n", 1),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := parseLog(log)
			require.Error(t, err)
		})
	}
	t.Run("identity cannot be chosen by client", func(t *testing.T) {
		for _, row := range []struct {
			class, authorized, kind, user string
			want                          string
		}{
			{"auth-service", "daemon/real", "session", "", "census_output"},
			{"static-user", "service", "", "not an nkey of the hub's configuration", "census_output"},
			{"static-user", "UAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "", "not in the hub's configuration", "census_output"},
			{"session-user", "UAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "daemon", "members", "census_output"},
		} {
			got := fixtureReading(t)
			got.Servers[0].Connections = []Connection{{CID: "1", State: "open", AuthorizedUser: row.authorized, Class: row.class, Kind: row.kind, User: row.user, Start: "2026-12-23T11:00:00Z", Type: "client"}}
			reason := evaluate(got, nil, nil, fixtureRule())
			require.NotNil(t, reason)
			require.Equal(t, row.want, reason.Code)
		}
	})
	t.Run("empty drops retain all opens and recent closed", func(t *testing.T) {
		got := fixtureReading(t)
		require.Nil(t, evaluate(got, nil, nil, fixtureRule()))
		retained := retainRecent(got)
		require.Len(t, retained.Servers[0].Connections, 4)
		require.Equal(t, []string{"9007199254740993", "2", "3", "5"}, []string{retained.Servers[0].Connections[0].CID, retained.Servers[0].Connections[1].CID, retained.Servers[0].Connections[2].CID, retained.Servers[0].Connections[3].CID})
		got.Servers[0].ClosedWindow = ClosedWindow{Complete: false, Since: "2026-12-23T11:59:30Z"}
		reason := evaluate(got, nil, nil, fixtureRule())
		require.NotNil(t, reason)
		require.Equal(t, "closed_window", reason.Code)
	})
}

func TestCensusEvaluatorUsesTheFullMonotonicWindow(t *testing.T) {
	for _, now := range []string{"2026-12-23T12:00:00Z", "2026-12-25T12:00:00Z"} {
		t.Run(now, func(t *testing.T) {
			got := fixtureReading(t)
			got.GuardLookbackNanos = "180000000000"
			serverNow, err := time.Parse(time.RFC3339Nano, now)
			require.NoError(t, err)
			got.Servers[0].VarzAfter.Now = now
			got.Servers[0].VarzBefore.Now = serverNow.Add(-3 * time.Minute).Format(time.RFC3339Nano)
			got.Servers[0].Connections = []Connection{{CID: "42", State: "closed", AuthorizedUser: "session/real", Class: "auth-service", Kind: "session", Lang: "go", Type: "client", Start: "2026-12-23T11:00:00Z", Stop: serverNow.Add(-3 * time.Minute).Format(time.RFC3339Nano), Reason: "Client Closed"}}
			reason := evaluate(got, []string{"session"}, nil, fixtureRule())
			require.NotNil(t, reason)
			require.Equal(t, "closed_recent", reason.Code)
			require.Contains(t, reason.Message, "42")
			got.Servers[0].Connections[0].Stop = serverNow.Add(-4*time.Minute - time.Nanosecond).Format(time.RFC3339Nano)
			require.Nil(t, evaluate(got, []string{"session"}, nil, fixtureRule()))
		})
	}
	for _, bad := range []string{"", "-1", "900000000001", "1.5", "18446744073709551616"} {
		got := fixtureReading(t)
		got.GuardLookbackNanos = bad
		require.NotNil(t, evaluate(got, nil, nil, fixtureRule()), bad)
	}
}

func TestCensusEnvelopeBoundsAndStrictDecoding(t *testing.T) {
	provenance := Provenance{RunID: "1234", Attempt: "2", Commit: strings.Repeat("a", 40)}
	reading := fixtureReading(t)
	out, err := EncodeEnvelope(provenance, Success(reading))
	require.NoError(t, err)
	require.True(t, strings.HasSuffix(out, "\n"))
	gotProvenance, result, err := DecodeEnvelope(out)
	require.NoError(t, err)
	require.Equal(t, provenance, gotProvenance)
	require.Equal(t, reading, *result.Reading)
	for name, bad := range map[string]string{
		"missing schema":      strings.Replace(out, `"schemaVersion":1,`, "", 1),
		"duplicate field":     strings.Replace(out, `"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`, 1),
		"trailing":            out + `{}`,
		"missing reason":      strings.Replace(out, `,"reason":null`, "", 1),
		"bad compression":     `{"schemaVersion":1,"runId":"1","attempt":"1","commit":"a","reading":{"encoding":"gzip+base64","data":"e30="},"reason":null}`,
		"too large transport": strings.Repeat(" ", 450*1024+1),
	} {
		t.Run(name, func(t *testing.T) { _, _, err := DecodeEnvelope(bad); require.Error(t, err) })
	}
	t.Run("ASCII reasons", func(t *testing.T) {
		encoded, err := EncodeEnvelope(provenance, Refused("read_failed", "réponse ✗"))
		require.NoError(t, err)
		for _, b := range []byte(encoded) {
			require.Less(t, b, byte(128))
		}
		_, decoded, err := DecodeEnvelope(encoded)
		require.NoError(t, err)
		require.Equal(t, "réponse ✗", decoded.NoReading.Message)
	})
	t.Run("transport boundary includes newline", func(t *testing.T) {
		base, err := EncodeEnvelope(provenance, Refused("read_failed", ""))
		require.NoError(t, err)
		for _, delta := range []int{-1, 0, 1} {
			message := strings.Repeat("x", 450*1024-len(base)+delta)
			encoded, err := EncodeEnvelope(provenance, Refused("read_failed", message))
			require.NoError(t, err)
			require.LessOrEqual(t, len(encoded), 450*1024)
			_, decoded, err := DecodeEnvelope(encoded)
			require.NoError(t, err)
			if delta <= 0 {
				require.Equal(t, message, decoded.NoReading.Message)
			} else {
				require.Equal(t, "census_output", decoded.NoReading.Code)
			}
		}
	})
	t.Run("bounded expansion", func(t *testing.T) {
		var b bytes.Buffer
		zw := gzip.NewWriter(&b)
		chunk := bytes.Repeat([]byte(" "), 1024*1024)
		for range 64 {
			_, err := zw.Write(chunk)
			require.NoError(t, err)
		}
		_, err := zw.Write([]byte("x"))
		require.NoError(t, err)
		require.NoError(t, zw.Close())
		raw := fmt.Sprintf(`{"schemaVersion":1,"runId":"1","attempt":"1","commit":"a","reading":{"encoding":"gzip+base64","data":%q},"reason":null}`, base64.StdEncoding.EncodeToString(b.Bytes()))
		_, _, err = DecodeEnvelope(raw)
		require.Error(t, err)
	})
	t.Run("incompressible required rows never truncated", func(t *testing.T) {
		got := fixtureReading(t)
		noise := make([]byte, 400*1024)
		_, err := rand.Read(noise)
		require.NoError(t, err)
		got.Servers[0].Connections[0].Reason = base64.StdEncoding.EncodeToString(noise)
		encoded, err := EncodeEnvelope(provenance, Success(got))
		require.NoError(t, err)
		require.LessOrEqual(t, len(encoded), 450*1024)
		_, decoded, err := DecodeEnvelope(encoded)
		require.NoError(t, err)
		require.Nil(t, decoded.Reading)
		require.Equal(t, "census_output", decoded.NoReading.Code)
	})
	t.Run("result cannot mix outcomes", func(t *testing.T) {
		require.Error(t, (Result{}).Validate())
		require.Error(t, (Result{Reading: &reading, NoReading: &Reason{Code: "read_failed", Message: "failed"}}).Validate())
		_, err := json.Marshal(reading)
		require.NoError(t, err)
	})
}
