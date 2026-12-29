package stores

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestARecordUpdateKeepsUnknownNestedBytes(t *testing.T) {
	body := []byte(`{"v":1,"mailbox_id":"m","log_id":"l","records_id":"r","fanout_id":"f","place":{"seq":7,"log_seq":9,"future": { "x": 1 }},"future": [ 1, 2 ]}`)
	value, err := DecodeSession(body)
	require.NoError(t, err)
	value.Place.Seq = 8
	encoded, err := EncodeSession(value)
	require.NoError(t, err)
	fields, err := readFields(encoded)
	require.NoError(t, err)
	place, err := readFields(fields["place"])
	require.NoError(t, err)
	require.Equal(t, `{ "x": 1 }`, string(place["future"]))
	require.Equal(t, `[ 1, 2 ]`, string(fields["future"]))
	again, err := DecodeSession(encoded)
	require.NoError(t, err)
	require.Equal(t, uint64(8), again.Place.Seq)
}

func TestAHigherRecordVersionCannotBeWrittenBack(t *testing.T) {
	_, err := DecodeSession([]byte(`{"v":2,"place":{"seq":0,"log_seq":0}}`))
	require.ErrorIs(t, err, ErrRecordVersion)
}

func TestNamedRecordKeysAndValuesKeepTheirMeaning(t *testing.T) {
	for _, key := range []string{"session.ses_a", "list.ses_a", "replaced.ses_a", "look.ses_a", "duty.backlog", "duty.renewal", "duty.lists", "duty.looks", "compare.lists"} {
		require.NoError(t, checkRecordSize(key, nil))
	}
	for _, key := range []string{"hold.barrier", "duty.other", "compare.other", "session.*"} {
		require.Error(t, checkRecordSize(key, nil))
	}
	look, err := DecodeLook([]byte(`{"v":1,"for":"ses_b","since":7,"former":true,"future": {"keep": 1}}`))
	require.NoError(t, err)
	look.For = "ses_c"
	body, err := EncodeLook(look)
	require.NoError(t, err)
	fields, err := readFields(body)
	require.NoError(t, err)
	require.Equal(t, `{"keep": 1}`, string(fields["future"]))
	require.Contains(t, string(body), `"for":"ses_c"`)
	replaced, err := DecodeReplaced([]byte(`{"v":1,"sessions":[{"session":"ses_a","since":7,"back_by":12}],"left_out":0,"closed_at":9}`))
	require.NoError(t, err)
	body, err = EncodeReplaced(replaced)
	require.NoError(t, err)
	require.True(t, bytes.Contains(body, []byte(`"closed_at":9`)))
}

func TestClearedModeledFieldsDoNotReturnFromTheOriginal(t *testing.T) {
	value, err := DecodeLook([]byte(`{"v":1,"for":"ses_b","since":7,"former":true,"also":["ses_c"],"over":9,"future":{"keep":true}}`))
	require.NoError(t, err)
	value.Former, value.Also, value.Over = false, nil, nil
	body, err := EncodeLook(value)
	require.NoError(t, err)
	require.NotContains(t, string(body), `"former"`)
	require.NotContains(t, string(body), `"also"`)
	require.NotContains(t, string(body), `"over"`)
	require.Contains(t, string(body), `"future":{"keep":true}`)
}

func TestNestedListAndReplacementFieldsSurviveUpdates(t *testing.T) {
	const list = `{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":[],"list_id":"l","rests_on":null,"taken_off":{},"left_out":0,"sign_in":false}`
	body := []byte(`{"v":1,"records_id":"r","log_id":"l","newest":{"seq":7,"first_seq":7,"write":"11111111111111111111111111111111","count":1,"list":` + list + `,"future": { "number": 9007199254740991 }},"writing":{"log_id":"l","write":"22222222222222222222222222222222","count":2,"after":7,"write_before":"11111111111111111111111111111111","why":"change","above":7,"since":1,"list":` + list + `,"future": [ 1, 2 ]},"whole_wanted":{"above":8,"since":1,"future": { "keep": true }}}`)
	value, err := DecodeListCopy(body)
	require.NoError(t, err)
	value.Newest.Seq = 8
	value.Writing.TakenUp = new(int64(2))
	value.WholeWanted.Above = 0
	encoded, err := EncodeListCopy(value)
	require.NoError(t, err)
	fields, err := readFields(encoded)
	require.NoError(t, err)
	for name, want := range map[string]string{"newest": `{ "number": 9007199254740991 }`, "writing": `[ 1, 2 ]`, "whole_wanted": `{ "keep": true }`} {
		nested, err := readFields(fields[name])
		require.NoError(t, err)
		require.Equal(t, want, string(nested["future"]), name)
	}
	again, err := DecodeListCopy(encoded)
	require.NoError(t, err)
	require.Equal(t, uint64(8), again.Newest.Seq)
	require.Equal(t, int64(2), *again.Writing.TakenUp)
	require.Zero(t, again.WholeWanted.Above)

	replaced, err := DecodeReplaced([]byte(`{"v":1,"sessions":[{"session":"ses_a","since":1,"future": { "keep": true }}],"left_out":0,"closed_at":9}`))
	require.NoError(t, err)
	replaced.Sessions[0].BackBy, replaced.ClosedAt = 10, nil
	encoded, err = EncodeReplaced(replaced)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"closed_at"`)
	require.Contains(t, string(encoded), `"future":{ "keep": true }`)
	other, err := DecodeReplaced(encoded)
	require.NoError(t, err)
	require.Equal(t, uint64(10), other.Sessions[0].BackBy)
}

func TestOneThousandAdmittedReplacementNamesFitWithoutTruncation(t *testing.T) {
	value := Replaced{Sessions: make([]ReplacedName, 1000)}
	for i := range value.Sessions {
		value.Sessions[i] = ReplacedName{Session: string(bytes.Repeat([]byte("a"), 200)), Since: 1798525300000}
	}
	body, err := EncodeReplaced(value)
	require.NoError(t, err)
	again, err := DecodeReplaced(body)
	require.NoError(t, err)
	require.Len(t, again.Sessions, 1000)
	value.Sessions = append(value.Sessions, value.Sessions[0])
	_, err = EncodeReplaced(value)
	require.Error(t, err)
}

func TestAReceiptAfterAGapMayLeaveTheLogPlaceUnknown(t *testing.T) {
	const value = `{"v":1,"mailbox_id":"m","log_id":"l","records_id":"r","fanout_id":"f","place":{"seq":7,"log_seq":0}}`
	session, err := DecodeSession([]byte(value))
	require.NoError(t, err)
	require.Equal(t, uint64(7), session.Place.Seq)
	body, err := EncodeSession(session)
	require.NoError(t, err)
	again, err := DecodeSession(body)
	require.NoError(t, err)
	require.Equal(t, session.Place, again.Place)
	_, err = DecodeSession([]byte(`{"v":1,"mailbox_id":"m","log_id":"l","records_id":"r","fanout_id":"f","place":{"seq":0,"log_seq":7}}`))
	require.Error(t, err)
}

func TestAnUnfinishedListKeepsWhetherItsGapWasNoted(t *testing.T) {
	const body = `{"v":1,"records_id":"r","log_id":"l","writing":{"log_id":"l","write":"11111111111111111111111111111111","count":1,"after":0,"why":"lost","above":0,"noted":true,"since":1,"list":{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":[],"list_id":"l","rests_on":null,"taken_off":{},"left_out":0,"sign_in":false}}}`
	value, err := DecodeListCopy([]byte(body))
	require.NoError(t, err)
	require.True(t, value.Writing.Noted)
	encoded, err := EncodeListCopy(value)
	require.NoError(t, err)
	again, err := DecodeListCopy(encoded)
	require.NoError(t, err)
	require.True(t, again.Writing.Noted)
}

func TestAWholeListRequestOutsideItsRangeIsRefused(t *testing.T) {
	for _, wanted := range []string{`{"above":9007199254740992,"since":1}`, `{"above":9,"since":-1}`} {
		_, err := DecodeListCopy([]byte(`{"v":1,"records_id":"r","log_id":"l","whole_wanted":` + wanted + `}`))
		require.Error(t, err)
	}
}
