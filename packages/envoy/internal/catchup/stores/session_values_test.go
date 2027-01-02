package stores

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
)

func rewritten[T any](t *testing.T, stored string, decode func(json.RawMessage) (T, error), encode func(T) (json.RawMessage, error)) string {
	t.Helper()
	value, err := decode(json.RawMessage(stored))
	require.NoError(t, err)
	body, err := encode(value)
	require.NoError(t, err)
	return string(body)
}

func TestAStoredGapKeepsWhatThisBuildDoesNotKnow(t *testing.T) {
	const gaps = `[{"from": "<a & b>","gap_id":"0123456789abcdef0123456789abcdef","kind":"lost","last_lost":12,"mailbox_id":"m","noted":true,"open_start":true,"reason":"stood_still","session":"ses_a","since":1798525300000,"zone":{ "x": 9007199254740993 }},{"gap_id":"fedcba9876543210fedcba9876543210","kind":"went_to","mailbox_id":"m","session":"ses_a","since":1798525300001,"to":"ses_b"}]`
	const late = `[{"from": [ 1, 2 ],"given_at":1798525300000,"log_id":"log-gone","log_seq":900,"seq":7},{"log_seq":901,"seq":8}]`
	const refused = `[{"notice":"0123456789abcdef0123456789abcdef","seq":7,"zone":null}]`
	const asked = `[{"seq":7,"since":1798525300000,"zone":"\u00e9"}]`
	const firstSeen = `{"from": { "x": 1 },"log_id":"l","log_last":9,"records_id":"r"}`
	const doneFor = `{"log_id":"l","records_id":"r","zone":[ 1 ]}`
	sameGaps := strings.ReplaceAll(gaps, `"from": `, `"from":`)
	require.Equal(t, sameGaps, rewritten(t, gaps, DecodeGaps, EncodeGaps))
	for _, numbers := range []string{late, refused, asked} {
		require.Equal(t, strings.ReplaceAll(numbers, `"from": `, `"from":`), rewritten(t, numbers, DecodeNumbered, EncodeNumbered))
	}
	for _, compared := range []string{firstSeen, doneFor} {
		require.Equal(t, strings.ReplaceAll(compared, `"from": `, `"from":`), rewritten(t, compared, DecodeCompared, func(value *Compared) (json.RawMessage, error) { return EncodeCompared(*value) }))
	}

	open, err := DecodeGaps(json.RawMessage(gaps))
	require.NoError(t, err)
	open[0].Noted, open[0].OpenStart, open[0].LastLost = false, false, 14
	body, err := EncodeGaps(open[:1])
	require.NoError(t, err)
	require.Equal(t, `[{"from":"<a & b>","gap_id":"0123456789abcdef0123456789abcdef","kind":"lost","last_lost":14,"mailbox_id":"m","reason":"stood_still","session":"ses_a","since":1798525300000,"zone":{ "x": 9007199254740993 }}]`, string(body))
}

func TestALateNumberSaysUnderWhichLogItCounts(t *testing.T) {
	late, err := DecodeNumbered(json.RawMessage(`[{"given_at":1798525300000,"log_id":"log-gone","log_seq":900,"seq":7},{"log_seq":12,"seq":8}]`))
	require.NoError(t, err)
	require.Equal(t, "log-gone", late[0].LogID)
	require.Empty(t, late[1].LogID)
	late[0].LogSeq, late[0].LogID = 13, ""
	body, err := EncodeNumbered(late)
	require.NoError(t, err)
	require.Equal(t, `[{"given_at":1798525300000,"log_seq":13,"seq":7},{"log_seq":12,"seq":8}]`, string(body))
}

func TestARefusedNumberSaysThatItsSenderHasBeenTold(t *testing.T) {
	t.Parallel()
	refused, err := DecodeNumbered(json.RawMessage(`[{"notice":"0123456789abcdef0123456789abcdef","seq":7,"told":true},{"notice":"0123456789abcdef0123456789abcdef","seq":8}]`))
	require.NoError(t, err)
	require.True(t, refused[0].Told)
	require.False(t, refused[1].Told)
	refused[0].Told, refused[1].Told = false, true
	body, err := EncodeNumbered(refused)
	require.NoError(t, err)
	require.Equal(t, `[{"notice":"0123456789abcdef0123456789abcdef","seq":7},{"notice":"0123456789abcdef0123456789abcdef","seq":8,"told":true}]`, string(body))
}

func TestTheGapsOfARecordGoBackIntoIt(t *testing.T) {
	record, err := DecodeSession([]byte(sessionWithGaps))
	require.NoError(t, err)
	gaps, err := DecodeGaps(record.Gaps)
	require.NoError(t, err)
	require.Len(t, gaps, 2)
	require.Equal(t, StoredGap{ID: "fedcba9876543210fedcba9876543210", Kind: "went_to", Session: "ses_a", MailboxID: "m", Since: 1798525300001, To: "ses_b", Noted: true, fields: gaps[1].fields}, gaps[1])
	record.Gaps, err = EncodeGaps(gaps[:1])
	require.NoError(t, err)
	body, err := EncodeSession(record)
	require.NoError(t, err)
	again, err := DecodeSession(body)
	require.NoError(t, err)
	left, err := DecodeGaps(again.Gaps)
	require.NoError(t, err)
	require.Len(t, left, 1)
	require.Equal(t, uint64(12), left[0].LastLost)
	require.Equal(t, `{ "x": 1 }`, string(left[0].fields["future"]))
}

func TestARecordWithoutGapsOrNumbersHasNoWordForThem(t *testing.T) {
	record, err := DecodeSession([]byte(sessionWithGaps))
	require.NoError(t, err)
	record.Gaps, err = EncodeGaps(nil)
	require.NoError(t, err)
	record.Late, err = EncodeNumbered([]Numbered{})
	require.NoError(t, err)
	body, err := EncodeSession(record)
	require.NoError(t, err)
	fields, err := jsonobject.Decode(body)
	require.NoError(t, err)
	require.NotContains(t, fields, "gaps")
	require.NotContains(t, fields, "late")
	for _, absent := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`[]`)} {
		gaps, err := DecodeGaps(absent)
		require.NoError(t, err)
		require.Empty(t, gaps)
		numbers, err := DecodeNumbered(absent)
		require.NoError(t, err)
		require.Empty(t, numbers)
	}
}

func TestMalformedGapsAreRefused(t *testing.T) {
	const good = `{"gap_id":"0123456789abcdef0123456789abcdef","kind":"lost","last_lost":12,"mailbox_id":"m","session":"ses_a","since":1}`
	_, err := DecodeGaps(json.RawMessage(`[` + good + `]`))
	require.NoError(t, err)
	for name, gaps := range map[string]string{
		"no list":                       good,
		"no object":                     `[null]`,
		"a field twice":                 `[` + strings.Replace(good, `"since":1`, `"since":1,"since":2`, 1) + `]`,
		"no id":                         `[` + strings.Replace(good, `"gap_id":"0123456789abcdef0123456789abcdef",`, ``, 1) + `]`,
		"an id in capitals":             `[` + strings.Replace(good, `0123456789abcdef0`, `0123456789ABCDEF0`, 1) + `]`,
		"no kind":                       `[` + strings.Replace(good, `"lost"`, `""`, 1) + `]`,
		"no mailbox":                    `[` + strings.Replace(good, `"m"`, `""`, 1) + `]`,
		"a session that is none":        `[` + strings.Replace(good, `"ses_a"`, `"ses a"`, 1) + `]`,
		"a successor that is none":      `[` + strings.Replace(good, `"since":1`, `"since":1,"to":"ses *"`, 1) + `]`,
		"a time before 1970":            `[` + strings.Replace(good, `"since":1`, `"since":-1`, 1) + `]`,
		"a number above 2^53 - 1":       `[` + strings.Replace(good, `12`, `9007199254740992`, 1) + `]`,
		"a bad gap behind a good one":   `[` + good + `,{}]`,
		"open_start that is no boolean": `[` + strings.Replace(good, `"since":1`, `"since":1,"open_start":"yes"`, 1) + `]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeGaps(json.RawMessage(gaps))
			require.Error(t, err)
		})
	}
	_, err = EncodeGaps([]StoredGap{{ID: "short", Kind: "lost", Session: "ses_a", MailboxID: "m"}})
	require.Error(t, err)
}

func TestMalformedNumbersAreRefused(t *testing.T) {
	for name, numbers := range map[string]string{
		"no list":                         `{"seq":7}`,
		"no object":                       `[7]`,
		"no number":                       `[{"since":1}]`,
		"a number above 2^53 - 1":         `[{"seq":9007199254740992}]`,
		"a log number above 2^53 - 1":     `[{"seq":7,"log_seq":9007199254740992}]`,
		"a time before 1970":              `[{"seq":7,"since":-1}]`,
		"a gift before 1970":              `[{"seq":7,"given_at":-1}]`,
		"a bad number behind a good one":  `[{"seq":7},{"seq":0}]`,
		"a number twice in the same item": `[{"seq":7,"seq":8}]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeNumbered(json.RawMessage(numbers))
			require.Error(t, err)
		})
	}
	_, err := EncodeNumbered([]Numbered{{LogSeq: 9}})
	require.Error(t, err)
}
