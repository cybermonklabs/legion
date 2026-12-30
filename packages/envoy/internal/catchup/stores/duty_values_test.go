package stores

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestADutySaysForWhichStoresTheListsWereCompared(t *testing.T) {
	duty, err := DecodeDuty([]byte(`{"v":1,"holder":"11111111111111111111111111111111","since":1,"first_seen":{"log_id":"l","records_id":"r","log_last":9,"future": { "x": 1 }}}`))
	require.NoError(t, err)
	done, err := DecodeCompared(duty.DoneFor)
	require.NoError(t, err)
	require.Nil(t, done)
	seen, err := DecodeCompared(duty.FirstSeen)
	require.NoError(t, err)
	require.Equal(t, uint64(9), seen.LogLast)

	duty.DoneFor, err = EncodeCompared(Compared{LogID: seen.LogID, RecordsID: seen.RecordsID})
	require.NoError(t, err)
	seen.LogID, seen.LogLast = "l2", 12
	duty.FirstSeen, err = EncodeCompared(*seen)
	require.NoError(t, err)
	body, err := EncodeDuty(duty)
	require.NoError(t, err)
	duty, err = DecodeDuty(body)
	require.NoError(t, err)
	require.Equal(t, `{"log_id":"l","records_id":"r"}`, string(duty.DoneFor))
	require.Equal(t, `{"future":{ "x": 1 },"log_id":"l2","log_last":12,"records_id":"r"}`, string(duty.FirstSeen))
}

func TestADutyNamesTheSessionsThatAreOpen(t *testing.T) {
	const lease = `{"v":1,"holder":"11111111111111111111111111111111","since":1`
	duty, err := DecodeDuty([]byte(lease + `,"open":["ses_b"],"future":{ "x": 1 }}`))
	require.NoError(t, err)
	require.Equal(t, []string{"ses_b"}, duty.Open)

	duty.Open = make([]string, 100)
	for n := range duty.Open {
		duty.Open[n] = fmt.Sprintf("ses_%0196d", n)
	}
	named := duty.Open
	body, err := EncodeDuty(duty)
	require.NoError(t, err, "a hundred of the longest names have to fit")
	duty, err = DecodeDuty(body)
	require.NoError(t, err)
	require.Equal(t, named, duty.Open)
	duty.Open = append(duty.Open, "ses_b")
	_, err = EncodeDuty(duty)
	require.Error(t, err)

	duty.Open = nil
	body, err = EncodeDuty(duty)
	require.NoError(t, err)
	require.JSONEq(t, lease+`,"future":{"x":1}}`, string(body))
	_, err = DecodeDuty([]byte(lease + `,"open":["ses b"]}`))
	require.Error(t, err)
}

func TestMalformedComparedStoresAreRefused(t *testing.T) {
	const good = `{"log_id":"l","records_id":"r","log_last":9}`
	for name, compared := range map[string]string{
		"no object":               `[]`,
		"no log":                  strings.Replace(good, `"l"`, `""`, 1),
		"no records":              strings.Replace(good, `"records_id":"r",`, ``, 1),
		"a number above 2^53 - 1": strings.Replace(good, `9`, `9007199254740992`, 1),
		"a field twice":           strings.Replace(good, `"log_last":9`, `"log_last":9,"log_last":8`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := DecodeCompared(json.RawMessage(compared))
			require.Error(t, err)
			require.Nil(t, got)
		})
	}
	absent, err := DecodeCompared(json.RawMessage(`null`))
	require.NoError(t, err)
	require.Nil(t, absent)
	_, err = EncodeCompared(Compared{LogID: "l"})
	require.Error(t, err)
}
