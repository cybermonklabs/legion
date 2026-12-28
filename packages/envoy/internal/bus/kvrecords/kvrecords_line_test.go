package kvrecords

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestARecordsLineKeepsTheFormatsBytes(t *testing.T) {
	for _, row := range []struct {
		record Record
		golden string
	}{
		{
			Record{
				Seq:     7,
				Subject: "$KV.envoy_session_consumers.s-ses_<a>&b",
				Key:     "s-ses_<a>&b",
				Time:    time.Date(2026, 11, 21, 10, 0, 0, 123456789, time.FixedZone("x", 3600)),
				Headers: Headers{{Name: "KV-Operation", Values: []string{"DEL"}}, {Name: "Nats-Rollup", Values: []string{"sub", "<two>"}}},
				Data:    []byte("{\"name\":\"consumer \u00e9\"}\n"),
			},
			`{"seq":7,"subject":"$KV.envoy_session_consumers.s-ses_\u003ca\u003e\u0026b","key":"s-ses_\u003ca\u003e\u0026b",` +
				`"time":"2026-11-21T09:00:00.123456789Z","headers":{"KV-Operation":["DEL"],"Nats-Rollup":["sub","\u003ctwo\u003e"]},` +
				`"data":"eyJuYW1lIjoiY29uc3VtZXIgw6kifQo="}`,
		},
		{
			Record{Seq: 8, Subject: "$KV.envoy_session_consumers.k", Key: "k", Time: time.Unix(0, 5).UTC()},
			`{"seq":8,"subject":"$KV.envoy_session_consumers.k","key":"k","time":"1970-01-01T00:00:00.000000005Z","headers":{},"data":""}`,
		},
	} {
		encoded, err := encodeLine(row.record)
		require.NoError(t, err)
		require.Equal(t, row.golden, string(encoded), "sequence %d's line", row.record.Seq)
		decoded, err := decodeLine([]byte(row.golden + "\n"))
		require.NoError(t, err)
		require.Equal(t, row.record.Seq, decoded.Seq)
		require.Equal(t, row.record.Subject, decoded.Subject)
		require.Equal(t, row.record.Key, decoded.Key)
		require.True(t, row.record.Time.Equal(decoded.Time), "sequence %d's time read back as %s", row.record.Seq, decoded.Time)
		require.Equal(t, string(row.record.Headers.Block()), string(decoded.Headers.Block()), "sequence %d's headers", row.record.Seq)
		require.Equal(t, string(row.record.Data), string(decoded.Data), "sequence %d's data", row.record.Seq)
	}
}

func TestARestoreKeepsOnlyTheHeadersAFreshStreamTakes(t *testing.T) {
	headers := Headers{
		{Name: "Nats-Expected-Last-Subject-Sequence", Values: []string{"4"}},
		{Name: "KV-Operation", Values: []string{"DEL"}},
		{Name: "nats-expected-stream", Values: []string{"KV_old"}},
		{Name: "Nats-Expected-Last-Sequence", Values: []string{"9"}},
		{Name: "Nats-Expected-Last-Msg-Id", Values: []string{"m1"}},
		{Name: "Nats-Msg-Id", Values: []string{"m2"}},
		{Name: "Nats-Batch-Id", Values: []string{"b1"}},
		{Name: "Nats-Batch-Sequence", Values: []string{"1"}},
		{Name: "Nats-Batch-Commit", Values: []string{"1"}},
		{Name: "Nats-Rollup", Values: []string{"sub"}},
		{Name: "X-Envoy-Trace", Values: []string{"t1", "t2"}},
	}
	require.Equal(t, Headers{
		{Name: "KV-Operation", Values: []string{"DEL"}},
		{Name: "Nats-Rollup", Values: []string{"sub"}},
		{Name: "X-Envoy-Trace", Values: []string{"t1", "t2"}},
	}, restorable(headers))
	require.Len(t, headers, 11, "restorable changed the headers it was given")
}

func TestAnErrorNamesNoValue(t *testing.T) {
	const line = `{"seq":1,"subject":"$KV.b.k","key":"k","time":"2026-11-21T10:00:00.000000000Z","headers":{},"data":""}`
	for _, row := range []struct {
		name, canary, from, to, names string
	}{
		{"a seq out of range", "1844674407370955161600123456789", `"seq":1`, `"seq":1844674407370955161600123456789`, `"seq"`},
		{"a negative seq", "-987654321987", `"seq":1`, `"seq":-987654321987`, `"seq"`},
		{"a time that is no time", "CANARY-TIME", `"time":"2026-11-21T10:00:00.000000000Z"`, `"time":"CANARY-TIME"`, `"time"`},
		{"data that is a number", "987654321987", `"data":""`, `"data":987654321987`, `"data"`},
		{"data that is not base64", "CANARYDATA", `"data":""`, `"data":"CANARYDATA!!"`, "data"},
		{"a header value that is a number", "987654321987", `"headers":{}`, `"headers":{"X":[987654321987]}`, `header "X"`},
		{"a header value that is an object", "CANARY-HEADER", `"headers":{}`, `"headers":{"X":[{"CANARY-HEADER":1}]}`, `header "X"`},
		{"a line that is a number", "1844674407370955161600123456789", line, `1844674407370955161600123456789`, "JSON object"},
		{"a line that is not JSON", "ANARY-BARE", `"data":""`, `"data":CANARY-BARE`, "byte"},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := strings.Replace(line, row.from, row.to, 1)
			require.NotEqual(t, line, raw, "the row changed nothing")
			_, err := decodeLine([]byte(raw + "\n"))
			require.Error(t, err)
			require.NotContains(t, err.Error(), row.canary, "the error prints the value")
			require.Contains(t, err.Error(), row.names, "the error names no field")
		})
	}
	for _, row := range []struct{ name, block, canary, names string }{
		{"an opening line that is not NATS/1.0", "XNATS CANARY-OPEN\r\n\r\n", "CANARY-OPEN", "NATS/1.0"},
		{"a header line with no name", "NATS/1.0\r\nX: a\r\nCANARY-LINE\r\n\r\n", "CANARY-LINE", "line 3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := parseBlock([]byte(row.block))
			require.Error(t, err)
			require.NotContains(t, err.Error(), row.canary, "the error prints the header block's text")
			require.Contains(t, err.Error(), row.names)
		})
	}
}
