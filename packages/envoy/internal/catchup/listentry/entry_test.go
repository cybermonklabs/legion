package listentry_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const body = `{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{"scope":"public","member":"full"},"topics":["notifications.github.>"],"list_id":"list-a","rests_on":null,"sign_in":true,"taken_off":{},"left_out":0,"came_by":7,"future":{"keep":true}}`

func headers() map[string][]string {
	return map[string][]string{
		"Envoy-List-Write":        {"0123456789abcdef0123456789abcdef"},
		"Envoy-List-Count":        {"17"},
		"Envoy-List-Write-Before": {"abcdef0123456789abcdef0123456789"},
		"Envoy-List-Before":       {"90211"},
	}
}

func TestAListEntryKeepsIdentityCountRightsAndUnknownFields(t *testing.T) {
	entry, err := listentry.Decode(headers(), []byte(body))
	require.NoError(t, err)
	require.Equal(t, listentry.OwnList, entry.Kind())
	require.Equal(t, uint64(17), entry.Count)
	require.Equal(t, uint64(90211), entry.Before)
	require.Equal(t, "abcdef0123456789abcdef0123456789", entry.WriteBefore)
	require.Equal(t, uint64(7), *entry.List.CameBy)
	require.Empty(t, entry.List.FirstWrite)
	header, encoded, err := listentry.Encode(entry)
	require.NoError(t, err)
	require.Equal(t, headers(), header)
	require.NotContains(t, string(encoded), `\u003e`)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	require.JSONEq(t, `{"keep":true}`, string(fields["future"]))
	require.JSONEq(t, `{"scope":"public","member":"full"}`, string(fields["scope"]))
}

func TestEndsAndHandoversKeepTheirOwnMeaning(t *testing.T) {
	for name, row := range map[string]struct {
		body string
		kind listentry.Kind
	}{
		"own end":  {strings.Replace(body, `"topics":["notifications.github.>"]`, `"topics":[],"ended":"session"`, 1), listentry.OwnEnd},
		"move end": {strings.Replace(body, `"future":`, `"ended":"move","left_by":9,"future":`, 1), listentry.MoveEnd},
		"move end of a session that began on the new path": {strings.Replace(body, `"came_by":7`, `"ended":"move","left_by":9`, 1), listentry.MoveEnd},
		"handover": {strings.Replace(body, `"topics":["notifications.github.>"]`, `"handover":{"to":"ses_b","since":1798525300000,"of_list":8,"own_end":false}`, 1), listentry.Handover},
	} {
		t.Run(name, func(t *testing.T) {
			entry, err := listentry.Decode(headers(), []byte(row.body))
			require.NoError(t, err)
			require.Equal(t, row.kind, entry.Kind())
			h, b, err := listentry.Encode(entry)
			require.NoError(t, err)
			again, err := listentry.Decode(h, b)
			require.NoError(t, err)
			require.Equal(t, row.kind, again.Kind())
			if row.kind == listentry.Handover {
				require.Nil(t, again.List.Topics)
				require.Equal(t, "ses_b", again.List.Handover.To)
				require.Empty(t, again.List.Handover.OfWrite)
			}
		})
	}
}

func TestOnlyAListEntryHasAWriteID(t *testing.T) {
	write := headers()[listentry.HeaderWrite][0]
	twice := map[string][]string{listentry.HeaderWrite: {write, write}}
	require.Equal(t, write, listentry.WriteOf(native.SessionListPrefix+"some-session", headers()))
	require.Empty(t, listentry.WriteOf("notifications.github.push", headers()), "mail whose sender set the header")
	require.Empty(t, listentry.WriteOf(native.SessionListPrefix+"some-session", twice), "a list entry with two write ids")
}

func TestAListEntryRefusesRepeatedHeadersAndMalformedNumbers(t *testing.T) {
	for _, name := range []string{"Envoy-List-Write", "Envoy-List-Count", "Envoy-List-Write-Before", "Envoy-List-Before"} {
		t.Run(name, func(t *testing.T) {
			h := headers()
			h[strings.ToLower(name)] = h[name]
			_, err := listentry.Decode(h, []byte(body))
			require.Error(t, err)
		})
	}
	for _, value := range []string{"", "01", "+1", "1.0", "1e2", "-1", "9007199254740992"} {
		h := headers()
		h["Envoy-List-Count"] = []string{value}
		_, err := listentry.Decode(h, []byte(body))
		require.Error(t, err, value)
	}
	_, err := listentry.Decode(headers(), []byte(strings.Replace(body, `"came_by":7`, `"came_by":7,"came_by":8`, 1)))
	require.Error(t, err)
	_, err = listentry.Decode(headers(), []byte(strings.Replace(body, `"came_by":7`, `"came_by":7,"ended":"move","left_by":7`, 1)))
	require.Error(t, err)
}

func TestAnExtraFieldCannotReplaceAKnownOne(t *testing.T) {
	list, err := listentry.DecodeList([]byte(body))
	require.NoError(t, err)
	list.Extra["came_by"] = json.RawMessage(`8`)
	_, err = listentry.EncodeList(list)
	require.Error(t, err)
	delete(list.Extra, "came_by")
	_, err = listentry.EncodeList(list)
	require.NoError(t, err)
}

func TestStoredListObjectsRefuseRepeatedFieldsAndTrailingTokens(t *testing.T) {
	for name, stored := range map[string]string{
		"scope":     strings.Replace(body, `"scope":"public"`, `"scope":"public","scope":"other"`, 1),
		"from":      strings.TrimSuffix(body, "}") + `,"from":{"log_id":"l","log_seq":7,"log_seq":8}}`,
		"waiting":   strings.TrimSuffix(body, "}") + `,"waiting":{"since":1,"since":2,"topics":[]}}`,
		"handover":  strings.Replace(body, `"topics":["notifications.github.>"]`, `"handover":{"to":"ses_b","to":"ses_c","since":1,"of_list":7,"own_end":false}`, 1),
		"came_back": withCameBack(body, `{"after":7,"after":8,"projects":["ALPHA"],"others":false}`),
		"trailing":  body + ` null`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := listentry.DecodeList([]byte(stored))
			require.Error(t, err)
		})
	}
}

func TestRenewedListsKeepUnknownNestedValues(t *testing.T) {
	stored := strings.Replace(body, `"future":`, `"from":{"log_id":"log-a","log_seq":7,"future": { "keep": 1 }},"waiting":{"since":1,"topics":["notifications.future.>"],"future": [ 1, 2 ]},"future":`, 1)
	entry, err := listentry.Decode(headers(), []byte(stored))
	require.NoError(t, err)
	entry.List.From.LogSeq = 8
	entry.List.Waiting.Since = 2
	_, encoded, err := listentry.Encode(entry)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"future":{ "keep": 1 }`)
	require.Contains(t, string(encoded), `"future":[ 1, 2 ]`)
	again, err := listentry.DecodeList(encoded)
	require.NoError(t, err)
	require.Equal(t, uint64(8), again.From.LogSeq)
	require.Equal(t, int64(2), again.Waiting.Since)
	stored = strings.Replace(body, `"topics":["notifications.github.>"]`, `"handover":{"to":"ses_b","since":1,"of_list":7,"own_end":false,"future": { "keep": 2 }}`, 1)
	entry, err = listentry.Decode(headers(), []byte(stored))
	require.NoError(t, err)
	entry.List.Handover.To = "ses_c"
	_, encoded, err = listentry.Encode(entry)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"future":{ "keep": 2 }`)
	again, err = listentry.DecodeList(encoded)
	require.NoError(t, err)
	require.Equal(t, "ses_c", again.Handover.To)
}

const (
	firstWrite    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	repeatedWrite = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	identityBody  = `{"context_id":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc","scope":{},"list_id":"list-a","rests_on":null,"first_seq":8,"first_write":"` + firstWrite + `","sign_in":true,"taken_off":{},"left_out":0,"came_by":7,"handover":{"to":"ses_b","since":1,"of_list":9,"of_write":"` + repeatedWrite + `","own_end":false,"future": { "keep": 2 }},"future":{"keep":true}}`
)

func TestAStableWriteIdentityOutlivesANewPhysicalWriteAndALostNumber(t *testing.T) {
	entry, err := listentry.Decode(headers(), []byte(identityBody))
	require.NoError(t, err)
	require.Equal(t, "0123456789abcdef0123456789abcdef", entry.Write)
	require.Equal(t, firstWrite, entry.List.FirstWrite)
	require.Equal(t, repeatedWrite, entry.List.Handover.OfWrite)
	entry.Write = "dddddddddddddddddddddddddddddddd"
	entry.List.FirstSeq = nil
	header, encoded, err := listentry.Encode(entry)
	require.NoError(t, err)
	again, err := listentry.Decode(header, encoded)
	require.NoError(t, err)
	require.Equal(t, "dddddddddddddddddddddddddddddddd", again.Write)
	require.Nil(t, again.List.FirstSeq)
	require.Equal(t, firstWrite, again.List.FirstWrite)
	require.Equal(t, repeatedWrite, again.List.Handover.OfWrite)
	require.NotNil(t, again.List.CameBy)
	require.Equal(t, uint64(7), *again.List.CameBy)
	require.Contains(t, string(encoded), `"future":{ "keep": 2 }`)
}

func TestAMalformedStableWriteIdentityIsRefused(t *testing.T) {
	for name, value := range map[string]string{
		"null":      `null`,
		"empty":     `""`,
		"short":     `"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`,
		"uppercase": `"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"`,
		"not hex":   `"gggggggggggggggggggggggggggggggg"`,
		"number":    `7`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := listentry.DecodeList([]byte(strings.Replace(identityBody, `"`+firstWrite+`"`, value, 1)))
			require.Error(t, err)
			_, err = listentry.DecodeList([]byte(strings.Replace(identityBody, `"`+repeatedWrite+`"`, value, 1)))
			require.Error(t, err)
		})
	}
	list, err := listentry.DecodeList([]byte(identityBody))
	require.NoError(t, err)
	list.FirstWrite = "short"
	_, err = listentry.EncodeList(list)
	require.Error(t, err)
	list.FirstWrite = firstWrite
	list.Handover.OfWrite = "short"
	_, err = listentry.EncodeList(list)
	require.Error(t, err)
}

func TestAClearedStableWriteIdentityDoesNotReturnFromUnknownFields(t *testing.T) {
	list, err := listentry.DecodeList([]byte(identityBody))
	require.NoError(t, err)
	list.FirstWrite = "dddddddddddddddddddddddddddddddd"
	list.Handover.OfWrite = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	encoded, err := listentry.EncodeList(list)
	require.NoError(t, err)
	changed, err := listentry.DecodeList(encoded)
	require.NoError(t, err)
	require.Equal(t, "dddddddddddddddddddddddddddddddd", changed.FirstWrite)
	require.Equal(t, "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", changed.Handover.OfWrite)
	changed.FirstWrite = ""
	changed.Handover.OfWrite = ""
	encoded, err = listentry.EncodeList(changed)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "first_write")
	require.NotContains(t, string(encoded), "of_write")
	require.Contains(t, string(encoded), `"future":{ "keep": 2 }`)
	cleared, err := listentry.DecodeList(encoded)
	require.NoError(t, err)
	require.Empty(t, cleared.FirstWrite)
	require.Empty(t, cleared.Handover.OfWrite)
	require.JSONEq(t, `{"keep":true}`, string(cleared.Extra["future"]))
}

const (
	listNumber   = `"of_list":8,`
	listIdentity = `"of_write":"` + repeatedWrite + `",`
)

func handoverEntry(first, names string) string {
	return `{"context_id":"` + strings.Repeat("c", 64) + `",` + first + `"handover":{` + names + `"own_end":false,"since":1,"to":"ses_b"},"left_out":0,"list_id":"list-a","rests_on":null,"scope":{},"sign_in":false,"taken_off":{}}`
}

func TestAHandoverGoesBackWithTheNamesOfItsListThatItHad(t *testing.T) {
	for name, row := range map[string]struct {
		first   string
		names   string
		ofList  uint64
		ofWrite string
	}{
		"first written":                {"", listNumber + listIdentity, 8, repeatedWrite},
		"without an identity":          {"", listNumber, 8, ""},
		"back under the same log":      {`"first_seq":10,`, listNumber + listIdentity, 8, repeatedWrite},
		"back under a new log":         {"", listIdentity, 0, repeatedWrite},
		"first number under a new log": {`"first_seq":10,`, listIdentity, 0, repeatedWrite},
		"with a future field":          {"", `"future":{ "keep": 2 },` + listIdentity, 0, repeatedWrite},
	} {
		t.Run(name, func(t *testing.T) {
			stored := handoverEntry(row.first, row.names)
			entry, err := listentry.Decode(headers(), []byte(stored))
			require.NoError(t, err)
			require.Equal(t, listentry.Handover, entry.Kind())
			require.Equal(t, row.ofList, entry.List.Handover.OfList)
			require.Equal(t, row.ofWrite, entry.List.Handover.OfWrite)
			require.Equal(t, row.first != "", entry.List.FirstSeq != nil)
			require.Empty(t, entry.List.FirstWrite)
			_, encoded, err := listentry.Encode(entry)
			require.NoError(t, err)
			require.Equal(t, stored, string(encoded))
		})
	}
}

func TestAHandoverThatNamesNoListOrAMalformedNumberIsRefused(t *testing.T) {
	for name, names := range map[string]string{
		"neither":                     ``,
		"zero":                        `"of_list":0,`,
		"zero beside an identity":     `"of_list":0,` + listIdentity,
		"null beside an identity":     `"of_list":null,` + listIdentity,
		"too high beside an identity": `"of_list":9007199254740992,` + listIdentity,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := listentry.DecodeList([]byte(handoverEntry("", names)))
			require.Error(t, err)
		})
	}
}

func TestTheWriterLeavesOutAHandoverNumberThatIsZero(t *testing.T) {
	const future = `"future":{ "keep": 2 },`
	for name, row := range map[string]struct {
		number   uint64
		identity string
		names    string
	}{
		"both":           {8, repeatedWrite, listNumber + listIdentity},
		"number alone":   {8, "", listNumber},
		"identity alone": {0, repeatedWrite, listIdentity},
	} {
		t.Run(name, func(t *testing.T) {
			list, err := listentry.DecodeList([]byte(handoverEntry("", future+listNumber+listIdentity)))
			require.NoError(t, err)
			list.Handover.OfList, list.Handover.OfWrite = row.number, row.identity
			encoded, err := listentry.EncodeList(list)
			require.NoError(t, err)
			require.Equal(t, handoverEntry("", future+row.names), string(encoded))
		})
	}
}

func TestTheWriterRefusesAHandoverThatNamesNoList(t *testing.T) {
	list, err := listentry.DecodeList([]byte(handoverEntry("", listNumber+listIdentity)))
	require.NoError(t, err)
	list.Handover.OfList, list.Handover.OfWrite = 0, ""
	_, err = listentry.EncodeList(list)
	require.Error(t, err)
}

func withCameBack(stored, cameBack string) string {
	return strings.TrimSuffix(stored, "}") + `,"came_back":` + cameBack + `}`
}

func TestReturnedProjectsRoundTripUnderTheirLogNumber(t *testing.T) {
	plain, err := listentry.DecodeList([]byte(body))
	require.NoError(t, err)
	require.Nil(t, plain.CameBack)
	sixteen := []string{"ALPHA", "BRAVO", "CHARLIE", "DELTA", "ECHO", "FOXTROT", "GOLF", "HOTEL", "INDIA", "JULIET", "KILO", "LIMA", "MIKE", "NOVEMBER", "OSCAR", "PAPA"}
	for _, row := range []struct {
		cameBack string
		after    uint64
		projects []string
		others   bool
	}{
		{
			cameBack: `{"after":0,"projects":["ALPHA"],"others":false}`,
			after:    0,
			projects: []string{"ALPHA"},
			others:   false,
		},
		{
			cameBack: `{"after":9007199254740991,"projects":["ALPHA","BRAVO","CHARLIE","DELTA","ECHO","FOXTROT","GOLF","HOTEL","INDIA","JULIET","KILO","LIMA","MIKE","NOVEMBER","OSCAR","PAPA"],"others":true}`,
			after:    9007199254740991,
			projects: sixteen,
			others:   true,
		},
		{
			cameBack: `{"after":0,"projects":[],"others":true}`,
			after:    0,
			projects: []string{},
			others:   true,
		},
		{
			cameBack: `{"after":7,"projects":["BRAVO","ALPHA"],"others":false}`,
			after:    7,
			projects: []string{"BRAVO", "ALPHA"},
			others:   false,
		},
	} {
		list, err := listentry.DecodeList([]byte(withCameBack(body, row.cameBack)))
		require.NoError(t, err)
		require.NotNil(t, list.CameBack)
		require.Equal(t, row.after, list.CameBack.After)
		require.Equal(t, row.projects, list.CameBack.Projects)
		require.Equal(t, row.others, list.CameBack.Others)
		encoded, err := listentry.EncodeList(list)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(encoded, &fields))
		require.JSONEq(t, row.cameBack, string(fields["came_back"]))
		again, err := listentry.DecodeList(encoded)
		require.NoError(t, err)
		require.NotNil(t, again.CameBack)
		require.Equal(t, row.after, again.CameBack.After)
		require.Equal(t, row.projects, again.CameBack.Projects)
		require.Equal(t, row.others, again.CameBack.Others)
		repeated, err := listentry.EncodeList(again)
		require.NoError(t, err)
		require.JSONEq(t, string(encoded), string(repeated))
	}
}

func TestReturnedProjectsRefuseAnOverflowingNumberOrSeventeenthName(t *testing.T) {
	for name, cameBack := range map[string]string{
		"after too high":   `{"after":9007199254740992,"projects":["ALPHA"],"others":false}`,
		"seventeen names":  `{"after":7,"projects":["ALPHA","BRAVO","CHARLIE","DELTA","ECHO","FOXTROT","GOLF","HOTEL","INDIA","JULIET","KILO","LIMA","MIKE","NOVEMBER","OSCAR","PAPA","QUEBEC"],"others":true}`,
		"invalid project":  `{"after":7,"projects":["bad.project"],"others":false}`,
		"no-project token": `{"after":7,"projects":["_"],"others":false}`,
		"missing projects": `{"after":7,"others":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := listentry.DecodeList([]byte(withCameBack(body, cameBack)))
			require.Error(t, err)
			list, err := listentry.DecodeList([]byte(body))
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal([]byte(`{"came_back":`+cameBack+`}`), &list))
			_, err = listentry.EncodeList(list)
			require.Error(t, err)
		})
	}
}

func TestEveryCarriedEntryKeepsReturnedProjectsAndFutureFields(t *testing.T) {
	const cameBack = `{"after":90180,"projects":["ALPHA"],"others":false,"future": { "number": 9007199254740991, "names": [ "BETA" ] }}`
	const resetCameBack = `{"after":0,"projects":["ALPHA"],"others":false,"future": { "number": 9007199254740991, "names": [ "BETA" ] }}`
	for name, stored := range map[string]string{
		"renewal":  body,
		"own end":  strings.Replace(body, `"topics":["notifications.github.>"]`, `"topics":[],"ended":"session"`, 1),
		"move end": strings.Replace(body, `"future":`, `"ended":"move","left_by":9,"future":`, 1),
		"handover": strings.Replace(body, `"topics":["notifications.github.>"]`, `"handover":{"to":"ses_b","since":1,"of_list":8,"own_end":false}`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			entry, err := listentry.Decode(headers(), []byte(withCameBack(stored, cameBack)))
			require.NoError(t, err)
			require.NotNil(t, entry.List.CameBack)
			require.Equal(t, uint64(90180), entry.List.CameBack.After)
			require.Equal(t, []string{"ALPHA"}, entry.List.CameBack.Projects)
			require.False(t, entry.List.CameBack.Others)
			kind := entry.Kind()
			entry.Count++
			entry.Before = 90212
			entry.WriteBefore = entry.Write
			entry.Write = "11111111111111111111111111111111"
			header, encoded, err := listentry.Encode(entry)
			require.NoError(t, err)
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(encoded, &fields))
			require.JSONEq(t, cameBack, string(fields["came_back"]))
			require.Contains(t, string(fields["came_back"]), `"future":{ "number": 9007199254740991, "names": [ "BETA" ] }`)
			again, err := listentry.Decode(header, encoded)
			require.NoError(t, err)
			require.Equal(t, kind, again.Kind())
			require.NotNil(t, again.List.CameBack)
			require.Equal(t, uint64(90180), again.List.CameBack.After)
			require.Equal(t, []string{"ALPHA"}, again.List.CameBack.Projects)
			require.False(t, again.List.CameBack.Others)
			again.List.CameBack.After = 0
			_, repeated, err := listentry.Encode(again)
			require.NoError(t, err)
			fields = nil
			require.NoError(t, json.Unmarshal(repeated, &fields))
			require.JSONEq(t, resetCameBack, string(fields["came_back"]))
			require.Contains(t, string(fields["came_back"]), `"future":{ "number": 9007199254740991, "names": [ "BETA" ] }`)
			afterReset, err := listentry.DecodeList(repeated)
			require.NoError(t, err)
			require.NotNil(t, afterReset.CameBack)
			require.Zero(t, afterReset.CameBack.After)
			require.Equal(t, []string{"ALPHA"}, afterReset.CameBack.Projects)
			require.False(t, afterReset.CameBack.Others)
		})
	}
}

func TestClearedReturnedProjectsDoNotReturnFromUnknownFields(t *testing.T) {
	list, err := listentry.DecodeList([]byte(withCameBack(body, `{"after":7,"projects":["ALPHA"],"others":false}`)))
	require.NoError(t, err)
	require.NotNil(t, list.CameBack)
	list.CameBack = nil
	encoded, err := listentry.EncodeList(list)
	require.NoError(t, err)
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(encoded, &fields))
	require.NotContains(t, fields, "came_back")
	again, err := listentry.DecodeList(encoded)
	require.NoError(t, err)
	require.Nil(t, again.CameBack)
	repeated, err := listentry.EncodeList(again)
	require.NoError(t, err)
	fields = nil
	require.NoError(t, json.Unmarshal(repeated, &fields))
	require.NotContains(t, fields, "came_back")
}

func TestAClearedFieldOfAListOrItsPartsStaysCleared(t *testing.T) {
	parts := map[string]string{
		"from":      `{"log_id":"log-a","log_seq":7}`,
		"waiting":   `{"since":1,"topics":["notifications.github.>"]}`,
		"handover":  `{"to":"ses_b","since":1,"of_list":9,"of_write":"` + repeatedWrite + `","own_end":true}`,
		"came_back": `{"after":7,"projects":["ALPHA"],"others":true}`,
	}
	optional := map[string]string{
		"topics": `["notifications.github.>"]`, "first_seq": `8`, "first_write": `"` + firstWrite + `"`, "left_out_since": `5`,
		"came_by": `7`, "left_by": `6`, "ended": `"session"`,
	}
	maps.Copy(optional, parts)
	object := func(t *testing.T, body []byte) map[string]json.RawMessage {
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(body, &fields))
		return fields
	}
	modeled := func(typ reflect.Type) map[int]string {
		tags := map[int]string{}
		for i := range typ.NumField() {
			if tag := typ.Field(i).Tag.Get("json"); tag != "" && tag != "-" {
				tags[i] = tag
			}
		}
		return tags
	}

	for i, tag := range modeled(reflect.TypeFor[listentry.List]()) {
		name, omitted := strings.CutSuffix(tag, ",omitempty")
		t.Run("list/"+name, func(t *testing.T) {
			stored := object(t, []byte(`{"context_id":"`+strings.Repeat("c", 64)+`","scope":{},"topics":[],"list_id":"list-a","rests_on":9,"sign_in":true,"taken_off":{},"left_out":3,"future":1}`))
			if omitted {
				require.Contains(t, optional, name, "give the new field a value here")
				stored[name] = json.RawMessage(optional[name])
			}
			if name == "topics" {
				stored["handover"] = json.RawMessage(parts["handover"])
			}
			require.Contains(t, stored, name)
			body, err := json.Marshal(stored)
			require.NoError(t, err)
			list, err := listentry.DecodeList(body)
			require.NoError(t, err)
			require.Equal(t, map[string]json.RawMessage{"future": json.RawMessage(`1`)}, list.Extra)
			if !omitted {
				return
			}
			reflect.ValueOf(&list).Elem().Field(i).SetZero()
			body, err = listentry.EncodeList(list)
			require.NoError(t, err)
			require.NotContains(t, object(t, body), name)
		})
	}

	for part, value := range map[string]any{"from": &listentry.Position{}, "waiting": &listentry.Waiting{}, "handover": &listentry.HandoverTo{}, "came_back": &listentry.CameBack{}} {
		t.Run(part, func(t *testing.T) {
			body := []byte(strings.TrimSuffix(parts[part], "}") + `,"future":1}`)
			stored := object(t, body)
			require.NoError(t, json.Unmarshal(body, value))
			fields := reflect.ValueOf(value).Elem()
			tags := modeled(fields.Type())
			for i := range tags {
				fields.Field(i).SetZero()
			}
			body, err := json.Marshal(value)
			require.NoError(t, err)
			written := object(t, body)
			require.Equal(t, `1`, string(written["future"]))
			for _, tag := range tags {
				name, omitted := strings.CutSuffix(tag, ",omitempty")
				require.Contains(t, stored, name, "give the new field a value here")
				require.NotEqual(t, string(stored[name]), string(written[name]), name)
				if omitted {
					require.NotContains(t, written, name)
				}
			}
		})
	}
}

func TestTheLargestListEntryFitsItsBound(t *testing.T) {
	const (
		number       = "9007199254740991"
		moment       = "9223372036854775807"
		sessionBytes = 200
	)
	list := func(items []string) string { return `["` + strings.Join(items, `","`) + `"]` }

	rightsProjects := make([]string, 1_210)
	for i := range rightsProjects {
		rightsProjects[i] = fmt.Sprintf("P%09d", i)
	}
	rights, err := native.EncodeTokenAnswer(native.TokenAnswer{
		Scope: "public", Projects: rightsProjects, Owner: strings.Repeat("o", 64),
		BindingGeneration: 9_007_199_254_740_991, OnBehalfOf: strings.Repeat("b", 453),
	})
	require.NoError(t, err)
	require.Equal(t, 16_384, len(rights))

	topics := make([]string, 117)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.github.owner.%0515d.>", i)
	}
	require.Equal(t, 64_000, len(list(topics)))
	reasons := []string{"ci_not_yet", "limited_member", "name_of_another_session", "no_right", "not_a_topic", "private_lane", "private_project", "raw_ci"}
	takenOff := make([]string, len(reasons))
	for i, reason := range reasons {
		takenOff[i] = `"` + reason + `":` + list([]string{topics[i]})
	}
	returned := make([]string, 16)
	for i := range returned {
		returned[i] = fmt.Sprintf("PROJECT%03d", i+1)
	}

	stored := `{"came_back":{"after":` + number + `,"others":false,"projects":` + list(returned) + `}` +
		`,"came_by":` + number +
		`,"context_id":"` + strings.Repeat("c", 64) + `"` +
		`,"first_seq":` + number + `,"first_write":"` + firstWrite + `"` +
		`,"from":{"log_id":"` + strings.Repeat("l", 97) + `","log_seq":` + number + `}` +
		`,"handover":{"of_list":` + number + `,"of_write":"` + repeatedWrite + `","own_end":false,"since":` + moment + `,"to":"` + strings.Repeat("s", sessionBytes) + `"}` +
		`,"left_out":` + number + `,"left_out_since":` + moment +
		`,"list_id":"` + strings.Repeat("i", 97) + `"` +
		`,"rests_on":` + number + `,"scope":` + string(rights) + `,"sign_in":false` +
		`,"taken_off":{` + strings.Join(takenOff, ",") + `}` +
		`,"topics":` + list(topics[8:116]) +
		`,"waiting":{"since":` + moment + `,"topics":` + list(topics[116:]) + `}}`
	entry, err := listentry.Decode(headers(), []byte(stored))
	require.NoError(t, err)
	require.Equal(t, listentry.Handover, entry.Kind())
	_, encoded, err := listentry.Encode(entry)
	require.NoError(t, err)
	require.Equal(t, 81_770, len(encoded))
	require.True(t, stored == string(encoded), "the entry was written back with other bytes")

	withFuture := func(n int) string {
		return strings.TrimSuffix(stored, "}") + `,"future":"` + strings.Repeat("a", n) + `"}`
	}
	full, err := listentry.DecodeList([]byte(withFuture(138)))
	require.NoError(t, err)
	encoded, err = listentry.EncodeList(full)
	require.NoError(t, err)
	require.Equal(t, 81_920, len(encoded))
	_, err = listentry.DecodeList([]byte(withFuture(139)))
	require.Error(t, err)
	full.Extra["future"] = json.RawMessage(`"` + strings.Repeat("a", 139) + `"`)
	_, err = listentry.EncodeList(full)
	require.Error(t, err)
}
