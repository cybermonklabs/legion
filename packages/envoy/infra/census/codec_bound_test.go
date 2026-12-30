package census

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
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
