package stores

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
)

const historyListCopy = `{"v":1,"records_id":"r","log_id":"l","newest":{"seq":25,"first_seq":20,"write":"11111111111111111111111111111111","first_write":"44444444444444444444444444444444","count":17,"list":{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"topics":[],"list_id":"l","rests_on":null,"first_seq":20,"first_write":"44444444444444444444444444444444","taken_off":{},"left_out":0,"sign_in":false}}`

func TestAFinishedListNamesItsFirstWriting(t *testing.T) {
	write, first, another := strings.Repeat("1", 32), strings.Repeat("4", 32), strings.Repeat("5", 32)
	for name, row := range map[string]struct {
		inList, inCopy string
		valid          bool
	}{
		"written once":                       {"", write, true},
		"written once, and another is named": {"", another, false},
		"written once, and none is named":    {"", "", false},
		"a repeat":                           {first, first, true},
		"a repeat, and its own id is named":  {first, write, false},
		"a repeat, and another is named":     {first, another, false},
		"a repeat, and none is named":        {first, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			value, err := DecodeListCopy([]byte(historyListCopy + `}`))
			require.NoError(t, err)
			require.Equal(t, first, value.Newest.FirstWrite)
			list := strings.Replace(string(value.Newest.List), `"first_seq":20,"first_write":"`+first+`",`, "", 1)
			if row.inList != "" {
				list = strings.Replace(list, `{`, `{"first_write":"`+row.inList+`",`, 1)
			}
			entry := *value.Newest
			entry.FirstWrite, entry.List = row.inCopy, []byte(list)
			for place, copied := range map[string]ListCopy{
				"newest": {RecordsID: "r", LogID: "l", Newest: &entry},
				"before": {RecordsID: "r", LogID: "l", Before: &entry},
			} {
				body, err := EncodeListCopy(copied)
				require.Equal(t, row.valid, err == nil, "write %s: %v", place, err)
				_, err = DecodeListCopy(body)
				require.Equal(t, row.valid, err == nil, "read %s: %v", place, err)
				require.Contains(t, string(body), `"first_write":"`+row.inCopy+`","list"`)
			}
		})
	}
}

func TestAFinishedListWithoutTheWordForItsFirstWritingIsRefused(t *testing.T) {
	_, err := DecodeListCopy([]byte(strings.Replace(historyListCopy, `"first_write":"44444444444444444444444444444444","count"`, `"count"`, 1) + `}`))
	require.ErrorContains(t, err, "first writing")
}

func TestAnUnfinishedListKeepsItsOwnLogIdentity(t *testing.T) {
	value, err := DecodeListCopy([]byte(historyListCopy + `}`))
	require.NoError(t, err)
	value.Writing = &WritingList{
		LogID: strings.Repeat("n", 100), Write: strings.Repeat("2", 32), Count: 18,
		After: 25, WriteBefore: value.Newest.Write, Why: "lost", Above: 25,
		Since: 1, List: value.Newest.List,
	}
	body, err := EncodeListCopy(value)
	require.NoError(t, err)
	again, err := DecodeListCopy(body)
	require.NoError(t, err)
	require.Equal(t, "l", again.LogID)
	require.Equal(t, strings.Repeat("n", 100), again.Writing.LogID)
	again.Writing.Noted = true
	body, err = EncodeListCopy(again)
	require.NoError(t, err)
	rewritten, err := DecodeListCopy(body)
	require.NoError(t, err)
	require.Equal(t, "l", rewritten.LogID)
	require.Equal(t, strings.Repeat("n", 100), rewritten.Writing.LogID)
}

func TestAnUnfinishedListRequiresItsLogIdentity(t *testing.T) {
	value, err := DecodeListCopy([]byte(historyListCopy + `}`))
	require.NoError(t, err)
	for name, field := range map[string]string{
		"missing":      "",
		"empty":        `"log_id":"",`,
		"not a string": `"log_id":7,`,
		"too long":     `"log_id":"` + strings.Repeat("n", 101) + `",`,
	} {
		t.Run(name, func(t *testing.T) {
			writing := `,"writing":{` + field + `"write":"22222222222222222222222222222222","count":18,"after":25,"write_before":"11111111111111111111111111111111","why":"lost","above":25,"since":1,"list":` + string(value.Newest.List) + `}}`
			_, err := DecodeListCopy([]byte(historyListCopy + writing))
			require.Error(t, err)
		})
	}
}

func TestAnUnfinishedListSaysWhyItIsWritten(t *testing.T) {
	value, err := DecodeListCopy([]byte(historyListCopy + `}`))
	require.NoError(t, err)
	for why, known := range map[string]bool{"change": true, "closed": true, "renewal": true, "lost": true, "": false, "move": false} {
		t.Run(why, func(t *testing.T) {
			writing := `,"writing":{"log_id":"l","write":"22222222222222222222222222222222","count":18,"after":25,"write_before":"11111111111111111111111111111111","why":"` + why + `","above":25,"since":1,"list":` + string(value.Newest.List) + `}}`
			_, err := DecodeListCopy([]byte(historyListCopy + writing))
			require.Equal(t, known, err == nil, "%v", err)
		})
	}
}

func TestAWholeListRequestKeepsEveryWhenItsBoundChanges(t *testing.T) {
	value, err := DecodeListCopy([]byte(`{"v":1,"records_id":"r","log_id":"l","whole_wanted":{"every":true,"since":1}}`))
	require.NoError(t, err)
	require.True(t, value.WholeWanted.Every)
	value.WholeWanted.Above = 25
	body, err := EncodeListCopy(value)
	require.NoError(t, err)
	again, err := DecodeListCopy(body)
	require.NoError(t, err)
	require.True(t, again.WholeWanted.Every)
	require.Equal(t, uint64(25), again.WholeWanted.Above)
	again.WholeWanted.Above = 0
	body, err = EncodeListCopy(again)
	require.NoError(t, err)
	restored, err := DecodeListCopy(body)
	require.NoError(t, err)
	require.True(t, restored.WholeWanted.Every)
	require.Zero(t, restored.WholeWanted.Above)
	require.Equal(t, int64(1), restored.WholeWanted.Since)
}

func TestAClearedEveryRequestDoesNotReturnFromUnknownFields(t *testing.T) {
	value, err := DecodeListCopy([]byte(`{"v":1,"records_id":"r","log_id":"l","whole_wanted":{"above":25,"every":true,"since":1,"future":{"keep":true}}}`))
	require.NoError(t, err)
	value.WholeWanted.Every = false
	body, err := EncodeListCopy(value)
	require.NoError(t, err)
	fields, err := jsonobject.Decode(body)
	require.NoError(t, err)
	wanted, err := jsonobject.Decode(fields["whole_wanted"])
	require.NoError(t, err)
	require.NotContains(t, wanted, "every")
	again, err := DecodeListCopy(body)
	require.NoError(t, err)
	require.False(t, again.WholeWanted.Every)
	require.Equal(t, uint64(25), again.WholeWanted.Above)
	require.JSONEq(t, `{"keep":true}`, string(again.WholeWanted.fields["future"]))
	_, err = DecodeListCopy([]byte(`{"v":1,"records_id":"r","log_id":"l","whole_wanted":{"every":"yes","since":1}}`))
	require.Error(t, err)
}
