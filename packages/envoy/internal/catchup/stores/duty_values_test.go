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

func TestADutySaysThatTheSessionsWithoutACopyWereCompared(t *testing.T) {
	const (
		lease    = `{"v":1,"holder":"11111111111111111111111111111111","since":1,"done_for":{"log_id":"l","records_id":"r"}`
		uncopied = `{"log_id":"l2","records_id":"r"}`
	)
	older, err := DecodeDuty([]byte(lease + `}`))
	require.NoError(t, err)
	marked, err := DecodeCompared(older.UncopiedFor)
	require.NoError(t, err)
	require.Nil(t, marked, "the value of an older build says that nobody was looked for yet")

	duty, err := DecodeDuty([]byte(lease + `,"uncopied_for":` + uncopied + `}`))
	require.NoError(t, err)
	marked, err = DecodeCompared(duty.UncopiedFor)
	require.NoError(t, err)
	require.Equal(t, "l2", marked.LogID)

	var olderBuild struct {
		Holder string   `json:"holder"`
		Since  int64    `json:"since"`
		Open   []string `json:"open,omitempty"`
	}
	fields, err := decodeValue("duty", []byte(lease+`,"uncopied_for":`+uncopied+`}`), &olderBuild)
	require.NoError(t, err)
	olderBuild.Since, olderBuild.Open = 9, []string{"ses_b"}
	body, err := encodeValue(fields, olderBuild)
	require.NoError(t, err)
	duty, err = DecodeDuty(body)
	require.NoError(t, err)
	require.Equal(t, uncopied, string(duty.UncopiedFor), "a build that does not know the word keeps it")
	require.Equal(t, int64(9), duty.Since)
	require.Equal(t, []string{"ses_b"}, duty.Open)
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
