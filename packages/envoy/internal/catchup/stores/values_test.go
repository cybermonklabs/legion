package stores

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const openGaps = `[{"gap_id":"0123456789abcdef0123456789abcdef","kind":"lost","session":"ses_a","mailbox_id":"m","last_lost":12,"since":1798525300000,"open_start":true,"noted":true,"reason":"stood_still","future": { "x": 1 }},{"gap_id":"fedcba9876543210fedcba9876543210","kind":"went_to","session":"ses_a","mailbox_id":"m","since":1798525300001,"to":"ses_b","noted":true}]`

const sessionWithGaps = `{"v":1,"mailbox_id":"m","log_id":"l","records_id":"records-a","fanout_id":"f","place":{"seq":7,"log_seq":900,"log_id":"log-gone"},"gaps":` + openGaps + `,"noted_lost":[[10,12],[15,15]],"future": [ 1, 2 ]}`

const smallSession = `{"v":1,"mailbox_id":"m","log_id":"l","records_id":"r","fanout_id":"f","place":{"seq":7,"log_seq":9}}`

func sessionWithRanges(field, ranges string) []byte {
	return []byte(strings.Replace(sessionWithGaps, `"noted_lost":[[10,12],[15,15]]`, fmt.Sprintf(`%q:%s`, field, ranges), 1))
}

func jsonArray(n int, item func(i int) string) json.RawMessage {
	items := make([]string, n)
	for i := range items {
		items[i] = item(i)
	}
	return json.RawMessage("[" + strings.Join(items, ",") + "]")
}

func sizedRecord(t *testing.T, body []byte, size int) []byte {
	t.Helper()
	const field = `,"future":"`
	const end = `"}`
	start := string(body[:len(body)-1]) + field
	padding := size - len(start) - len(end)
	require.GreaterOrEqual(t, padding, 0)
	return []byte(start + strings.Repeat("a", padding) + end)
}

func fullSession() Session { return sessionWithFullLists(97, 200) }

func replacedName(i, length int) string { return fmt.Sprintf("ses_%0*d", length-4, i) }

func sessionWithFullLists(identity, nameLength int) Session {
	const last = uint64(9_007_199_254_740_991)
	mailbox, log, store := strings.Repeat("m", identity), strings.Repeat("l", identity), strings.Repeat("s", 64)
	goneLog := strings.Repeat("g", identity)
	name := func(i int) string { return replacedName(i, nameLength) }
	raw := func(format string, args ...any) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(format, args...))
	}
	copyAt := raw(`{"seq":%d,"log_seq":%d,"log_id":%q}`, last, last, goneLog)

	var value Session
	value.MailboxID, value.LogID, value.RecordsID, value.FanoutID = mailbox, log, store, store
	value.Place = CopyPosition{Seq: last - 1_024, LogSeq: last - 1_024, LogID: goneLog}
	value.Handled = raw(`{"log_id":%q,"log_seq":%d,"message_id":%q}`, goneLog, last, strings.Repeat("d", 64))
	value.Gaps = jsonArray(32, func(i int) string {
		return fmt.Sprintf(`{"gap_id":"%032x","kind":"went_to","session":%q,"mailbox_id":%q,"since":%d,"to":%q,"noted":true}`, i, name(i), mailbox, last, name(i+1))
	})
	value.PassedUnseen = raw(`{"seq":%d,"told":true}`, last)
	value.Refused = jsonArray(256, func(i int) string {
		return fmt.Sprintf(`{"seq":%d,"notice":"%032x"}`, last-uint64(i), i)
	})
	value.ContextID = strings.Repeat("c", 64)
	value.NotedLost, value.Withheld = make([][2]uint64, 256), make([][2]uint64, 32)
	for _, ranges := range [][][2]uint64{value.NotedLost, value.Withheld} {
		for i := range ranges {
			to := last - 4*uint64(255-i)
			ranges[i] = [2]uint64{to - 1, to}
		}
	}
	value.MustAsk = jsonArray(256, func(i int) string {
		return fmt.Sprintf(`{"seq":%d,"since":%d}`, last-uint64(i), last)
	})
	value.Late = jsonArray(256, func(i int) string {
		return fmt.Sprintf(`{"seq":%d,"log_seq":%d,"log_id":%q,"given_at":%d}`, last-uint64(i), last-uint64(i), goneLog, last)
	})
	value.GivenAgain = raw(`{"mailbox_id":%q,"next":%d,"to":%d,"since":%d,"given_at":%d}`, mailbox, last, last, last, last)
	value.LastGivenAgain = raw(`{"request_id":"%032x","result":{"status":"marked","given_at":%d,"from":%d,"to":%d,"ends_open":false}}`, 1, last, last, last)
	value.Unfinished = make([]string, 1_000)
	value.Leaving = &Leaving{Since: int64(last), At: make([]int, 1_000)}
	for i := range value.Unfinished {
		value.Unfinished[i], value.Leaving.At[i] = name(i), i
	}
	value.StatedRecordsID = store
	value.OthersPlace, value.OthersPassedUnseen = copyAt, raw(`{"seq":%d,"by":%q,"told":true}`, last, name(0))
	value.MaybeUpTo = raw(`{"mailbox_id":%q,"seq":%d}`, mailbox, last)
	value.FormerHandled = raw(`{"log_id":%q,"log_seq":%d}`, goneLog, last)
	value.PlaceSetFor, value.FirstListOpen, value.MoveLost = last, true, last
	value.NotedListLost, value.NotedListAgain = last, last
	return value
}

func TestASessionUpdateKeepsEachGapUnderItsID(t *testing.T) {
	value, err := DecodeSession([]byte(sessionWithGaps))
	require.NoError(t, err)
	require.Equal(t, [][2]uint64{{10, 12}, {15, 15}}, value.NotedLost)
	value.Place.Seq, value.NotedLost = 12, [][2]uint64{{15, 15}, {18, 19}}
	body, err := EncodeSession(value)
	require.NoError(t, err)
	fields, err := jsonobject.Decode(body)
	require.NoError(t, err)
	require.Equal(t, openGaps, string(fields["gaps"]))
	require.Equal(t, `[[15,15],[18,19]]`, string(fields["noted_lost"]))
	require.Equal(t, `[ 1, 2 ]`, string(fields["future"]))

	again, err := DecodeSession(body)
	require.NoError(t, err)
	again.NotedLost = nil
	body, err = EncodeSession(again)
	require.NoError(t, err)
	fields, err = jsonobject.Decode(body)
	require.NoError(t, err)
	require.NotContains(t, fields, "noted_lost")
	require.Equal(t, openGaps, string(fields["gaps"]))
}

func TestMalformedRangesAreRefused(t *testing.T) {
	t.Parallel()
	for field, most := range map[string]int{"noted_lost": 256, "withheld": 32} {
		for name, ranges := range map[string]string{
			"one range too many":                  `[` + strings.Repeat(`[10,10],`, most) + `[10,10]]`,
			"a range from zero":                   `[[0,10]]`,
			"a range that runs back":              `[[10,9]]`,
			"a number above 2^53 - 1":             `[[10,9007199254740992]]`,
			"a bad range behind a good one":       `[[10,12],[16,15]]`,
			"a range without numbers":             `[[]]`,
			"a range without an end":              `[[10]]`,
			"a range with a third number":         `[[10,12,13]]`,
			"a third number behind a good range":  `[[10,12],[15,15,15]]`,
			"a third place that is null":          `[[10,12,null]]`,
			"null for a range":                    `[null]`,
			"null for the start":                  `[[null,12]]`,
			"null for the end":                    `[[10,null]]`,
			"texts for the numbers":               `[["10","12"]]`,
			"a fraction":                          `[[10,12.5]]`,
			"a number below zero":                 `[[-1,12]]`,
			"an object for a range":               `[{"from":10,"to":12}]`,
			"numbers without a range around them": `[10,12]`,
			"an object for the list":              `{"from":10,"to":12}`,
		} {
			t.Run(field+" "+name, func(t *testing.T) {
				_, err := DecodeSession(sessionWithRanges(field, ranges))
				require.Error(t, err)
			})
		}
	}
}

func TestLegalRangesKeepTheirNumbers(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"noted_lost", "withheld"} {
		for ranges, want := range map[string][][2]uint64{
			`[[1,1]]`: {{1, 1}},
			`[[10,12],[14,14],[9007199254740990,9007199254740991]]`: {{10, 12}, {14, 14}, {9_007_199_254_740_990, 9_007_199_254_740_991}},
		} {
			t.Run(field+" "+ranges, func(t *testing.T) {
				value, err := DecodeSession(sessionWithRanges(field, ranges))
				require.NoError(t, err)
				require.Equal(t, want, map[string][][2]uint64{"noted_lost": value.NotedLost, "withheld": value.Withheld}[field])
				body, err := EncodeSession(value)
				require.NoError(t, err)
				fields, err := jsonobject.Decode(body)
				require.NoError(t, err)
				require.Equal(t, ranges, string(fields[field]))
			})
		}
	}
}

func sessionLeaving(leaving string) []byte {
	return []byte(`{"v":1,"mailbox_id":"m","log_id":"l","records_id":"r","fanout_id":"f","place":{"seq":0,"log_seq":0},"unfinished":["ses_a","ses_b","ses_c"],"leaving":` + leaving + `}`)
}

func TestAMalformedLeavingGroupIsRefused(t *testing.T) {
	t.Parallel()
	for name, leaving := range map[string]string{
		"a first look at no time":          `{"since":0,"at":[0]}`,
		"a first look before all time":     `{"since":-5,"at":[0]}`,
		"a group without its first look":   `{"at":[0]}`,
		"a place below zero":               `{"since":5,"at":[-1,0]}`,
		"a place behind the last name":     `{"since":5,"at":[0,3]}`,
		"places that fall":                 `{"since":5,"at":[1,0]}`,
		"a place that stands there twice":  `{"since":5,"at":[1,1]}`,
		"places that fall behind good one": `{"since":5,"at":[0,2,1]}`,
		"a fraction":                       `{"since":5,"at":[0.5]}`,
		"a text for a place":               `{"since":5,"at":["0"]}`,
		"a list for the group":             `[0,2]`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeSession(sessionLeaving(leaving))
			require.Error(t, err)
		})
	}

	value, err := DecodeSession(sessionLeaving(`{"since":5,"at":[0,2]}`))
	require.NoError(t, err)
	value.Unfinished = value.Unfinished[:2]
	_, err = EncodeSession(value)
	require.Error(t, err, "a name has gone and the group still names its place")
}

func TestALeavingGroupKeepsItsPlacesAndUnknownFields(t *testing.T) {
	t.Parallel()
	value, err := DecodeSession(sessionLeaving(`{"since":1798525300004,"at":[0,2],"future": { "x": 1 }}`))
	require.NoError(t, err)
	require.Equal(t, int64(1_798_525_300_004), value.Leaving.Since)
	require.Equal(t, []int{0, 2}, value.Leaving.At)
	value.Leaving.At = []int{2}
	body, err := EncodeSession(value)
	require.NoError(t, err)
	fields, err := jsonobject.Decode(body)
	require.NoError(t, err)
	require.JSONEq(t, `{"since":1798525300004,"at":[2],"future":{"x":1}}`, string(fields["leaving"]))

	again, err := DecodeSession(body)
	require.NoError(t, err)
	again.Leaving = nil
	body, err = EncodeSession(again)
	require.NoError(t, err)
	fields, err = jsonobject.Decode(body)
	require.NoError(t, err)
	require.NotContains(t, fields, "leaving")
}

func TestAPlaceTakesTheLogOfItsNumber(t *testing.T) {
	body := []byte(`{"v":1,"mailbox_id":"m","log_id":"log-now","records_id":"r","fanout_id":"f","place":{"seq":7,"log_seq":900,"log_id":"log-gone","future":{"x":1}}}`)
	value, err := DecodeSession(body)
	require.NoError(t, err)
	require.Equal(t, "log-gone", value.Place.LogID)
	for _, step := range []struct {
		name        string
		seq, logSeq uint64
		logID       string
		want        string
	}{
		{"it stays", 7, 900, "log-gone", `{"seq":7,"log_seq":900,"log_id":"log-gone","future":{"x":1}}`},
		{"it moves to another log", 8, 30, "log-other", `{"seq":8,"log_seq":30,"log_id":"log-other","future":{"x":1}}`},
		{"it moves to the record's log", 9, 4, "", `{"seq":9,"log_seq":4,"future":{"x":1}}`},
	} {
		value.Place.Seq, value.Place.LogSeq, value.Place.LogID = step.seq, step.logSeq, step.logID
		body, err := EncodeSession(value)
		require.NoError(t, err, step.name)
		fields, err := jsonobject.Decode(body)
		require.NoError(t, err, step.name)
		require.JSONEq(t, step.want, string(fields["place"]), step.name)
		value, err = DecodeSession(body)
		require.NoError(t, err, step.name)
		require.Equal(t, step.logID, value.Place.LogID, step.name)
	}
}

func TestASessionWithEveryListFullAndEightMoreLossesFitsItsRecord(t *testing.T) {
	t.Parallel()
	value := fullSession()
	gaps, err := DecodeGaps(value.Gaps)
	require.NoError(t, err)
	for i := range 8 {
		gaps = append(gaps, StoredGap{
			ID: fmt.Sprintf("%032x", i+100), Kind: "lost", Session: gaps[0].Session, MailboxID: gaps[0].MailboxID, LastLost: 9_007_199_254_740_991,
			Since: 9_007_199_254_740_991, OpenStart: true, Noted: true, Reason: strings.Repeat("r", 32),
		})
	}
	value.Gaps, err = EncodeGaps(gaps)
	require.NoError(t, err)
	body, err := EncodeSession(value)
	require.NoError(t, err)
	t.Logf("a session with every list full takes %d of 344064 bytes and leaves %d", len(body), 344_064-len(body))
	require.LessOrEqual(t, len(body), 344_064)
	again, err := DecodeSession(body)
	require.NoError(t, err)
	require.Equal(t, value.Gaps, again.Gaps)
	require.Equal(t, value.NotedLost, again.NotedLost)
	require.Equal(t, value.Late, again.Late)
	require.Equal(t, value.Unfinished, again.Unfinished)
	require.Equal(t, value.Leaving.At, again.Leaving.At)
	rewritten, err := EncodeSession(again)
	require.NoError(t, err)
	require.Equal(t, body, rewritten)
}

func TestAThousandSessionsThatWentBackFitIntoARecord(t *testing.T) {
	t.Parallel()
	size := func(nameLength int) (int, error) {
		t.Helper()
		const identity = 65
		value := sessionWithFullLists(identity, nameLength)
		value.Unfinished, value.Leaving = nil, nil
		gaps, err := DecodeGaps(value.Gaps)
		require.NoError(t, err)
		for i := range 1_000 {
			gaps = append(gaps, StoredGap{
				ID: fmt.Sprintf("%032x", i+100), Kind: "went_back", Session: replacedName(i, nameLength), MailboxID: value.MailboxID,
				Since: 9_007_199_254_740_991, Noted: true,
			})
		}
		value.Gaps, err = EncodeGaps(gaps)
		require.NoError(t, err)
		body, err := EncodeSession(value)
		return len(body), err
	}
	taken, err := size(36)
	require.NoError(t, err)
	t.Logf("with ids of 36 characters the record takes %d of 344064 bytes", taken)
	longest := 36
	for ; err == nil; longest++ {
		_, err = size(longest + 1)
	}
	require.ErrorIs(t, err, ErrRecordTooLarge)
	require.Equal(t, 54, longest-1, "the longest id with which a record has room for all of them")
}

func TestARecordUpdateKeepsUnknownNestedBytes(t *testing.T) {
	body := []byte(`{"v":1,"mailbox_id":"m","log_id":"l","records_id":"r","fanout_id":"f","place":{"seq":7,"log_seq":9,"future": { "x": 1 }},"future": [ 1, 2 ]}`)
	value, err := DecodeSession(body)
	require.NoError(t, err)
	value.Place.Seq = 8
	encoded, err := EncodeSession(value)
	require.NoError(t, err)
	fields, err := jsonobject.Decode(encoded)
	require.NoError(t, err)
	place, err := jsonobject.Decode(fields["place"])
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

func TestARecordWithARepeatedFieldOrASecondObjectIsRefused(t *testing.T) {
	_, err := DecodeSession([]byte(smallSession))
	require.NoError(t, err)
	for name, body := range map[string]string{
		"a field twice in the record": strings.Replace(smallSession, `"log_id":"l"`, `"log_id":"l","log_id":"other"`, 1),
		"a field twice in its place":  strings.Replace(smallSession, `"seq":7`, `"seq":7,"seq":8`, 1),
		"a second record behind it":   smallSession + smallSession,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeSession([]byte(body))
			require.Error(t, err)
		})
	}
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
	fields, err := jsonobject.Decode(body)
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
	body := []byte(`{"v":1,"records_id":"r","log_id":"l","newest":{"seq":7,"first_seq":7,"write":"11111111111111111111111111111111","first_write":"11111111111111111111111111111111","count":1,"list":` + list + `,"future": { "number": 9007199254740991 }},"writing":{"log_id":"l","write":"22222222222222222222222222222222","count":2,"after":7,"write_before":"11111111111111111111111111111111","why":"change","above":7,"since":1,"list":` + list + `,"future": [ 1, 2 ]},"whole_wanted":{"above":8,"since":1,"future": { "keep": true }}}`)
	value, err := DecodeListCopy(body)
	require.NoError(t, err)
	value.Newest.Seq = 8
	value.Writing.TakenUp = new(int64(2))
	value.WholeWanted.Above = 0
	encoded, err := EncodeListCopy(value)
	require.NoError(t, err)
	fields, err := jsonobject.Decode(encoded)
	require.NoError(t, err)
	for name, want := range map[string]string{"newest": `{ "number": 9007199254740991 }`, "writing": `[ 1, 2 ]`, "whole_wanted": `{ "keep": true }`} {
		nested, err := jsonobject.Decode(fields[name])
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
		value.Sessions[i] = ReplacedName{Session: string(bytes.Repeat([]byte("a"), 200)), Since: 1798525300000, BackBy: native.JSONSequenceMax, Led: true}
	}
	body, err := EncodeReplaced(value)
	require.NoError(t, err)
	again, err := DecodeReplaced(body)
	require.NoError(t, err)
	require.Len(t, again.Sessions, 1000)
	value.Sessions = append(value.Sessions, value.Sessions[0])
	_, err = EncodeReplaced(value)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRecordTooLarge)
}

func TestReplacedNamesAboveTheirBytesAreRefusedWhole(t *testing.T) {
	value := Replaced{Sessions: make([]ReplacedName, 1000)}
	for i := range value.Sessions {
		value.Sessions[i] = ReplacedName{
			Session: strings.Repeat("a", 200), Since: 1798525300000,
			fields: Fields{"future": json.RawMessage(`"` + strings.Repeat("a", 100) + `"`)},
		}
	}
	_, err := EncodeReplaced(value)
	require.ErrorIs(t, err, ErrRecordTooLarge)
	store := recordStore(t, recordInfo)
	at := Record{Key: "replaced.ses_a", StoreID: "records-a"}
	_, err = store.WriteReplaced(t.Context(), time.Millisecond, at, value, false)
	require.ErrorIs(t, err, ErrRecordTooLarge)
	require.Len(t, store.api.Requests.(*recordAnswers).answers, 1, "the write asked the server")
}

type limitedCodec[T any] struct {
	kind, name, body string
	limit            int
	decode           func([]byte) (T, error)
	encode           func(T) ([]byte, error)
	write            func(*Store, context.Context, time.Duration, Record, T, bool) (RecordWrite, error)
	fields           func(T) Fields
}

func (c limitedCodec[T]) check(t *testing.T) {
	t.Helper()
	t.Run(c.kind, func(t *testing.T) {
		key := c.kind + "." + c.name
		largest := sizedRecord(t, []byte(c.body), c.limit)
		require.NoError(t, checkRecordSize(key, largest))
		value, err := c.decode(largest)
		require.NoError(t, err)
		encoded, err := c.encode(value)
		require.NoError(t, err)
		require.Equal(t, c.limit, len(encoded))

		larger := sizedRecord(t, []byte(c.body), c.limit+1)
		require.ErrorIs(t, checkRecordSize(key, larger), ErrRecordTooLarge)
		_, err = c.decode(larger)
		require.ErrorIs(t, err, ErrRecordTooLarge)
		_, err = c.decode(bytes.Replace(larger, []byte(`"v":1`), []byte(`"v":2`), 1))
		require.ErrorIs(t, err, ErrRecordVersion)

		fields := c.fields(value)
		future := string(fields["future"])
		fields["future"] = json.RawMessage(future[:len(future)-1] + `a"`)
		_, err = c.encode(value)
		require.ErrorIs(t, err, ErrRecordTooLarge)
		store := recordStore(t, recordInfo)
		_, err = store.WriteRecord(t.Context(), time.Millisecond, Record{Key: key, StoreID: "records-a"}, larger, false)
		require.ErrorIs(t, err, ErrRecordTooLarge)
		_, err = c.write(store, t.Context(), time.Millisecond, Record{Key: key, StoreID: "records-a"}, value, false)
		require.ErrorIs(t, err, ErrRecordTooLarge)
		require.Len(t, store.api.Requests.(*recordAnswers).answers, 1, "the write asked the server")
	})
}

func TestEachRecordKindTakesItsLimitAndRefusesOneMoreByte(t *testing.T) {
	limitedCodec[Session]{
		kind: "session", name: "ses_a", limit: 344_064, body: smallSession,
		decode: DecodeSession, encode: EncodeSession, write: (*Store).WriteSession,
		fields: func(value Session) Fields { return value.Fields },
	}.check(t)
	limitedCodec[ListCopy]{
		kind: "list", name: "ses_a", limit: 258_048, body: `{"v":1,"records_id":"r","log_id":"l"}`,
		decode: DecodeListCopy, encode: EncodeListCopy, write: (*Store).WriteListCopy,
		fields: func(value ListCopy) Fields { return value.Fields },
	}.check(t)
	limitedCodec[Replaced]{
		kind: "replaced", name: "ses_a", limit: 300_000, body: `{"v":1,"sessions":[],"left_out":0}`,
		decode: DecodeReplaced, encode: EncodeReplaced, write: (*Store).WriteReplaced,
		fields: func(value Replaced) Fields { return value.Fields },
	}.check(t)
	limitedCodec[Look]{
		kind: "look", name: "ses_a", limit: 4_096, body: `{"v":1,"for":"ses_b","since":7}`,
		decode: DecodeLook, encode: EncodeLook, write: (*Store).WriteLook,
		fields: func(value Look) Fields { return value.Fields },
	}.check(t)
	limitedCodec[Duty]{
		kind: "duty", name: "backlog", limit: 24_576, body: `{"v":1,"holder":"11111111111111111111111111111111","since":7}`,
		decode: DecodeDuty, encode: EncodeDuty, write: (*Store).WriteDuty,
		fields: func(value Duty) Fields { return value.Fields },
	}.check(t)
	limitedCodec[Comparison]{
		kind: "compare", name: "lists", limit: 4_096, body: `{"v":1,"session":"ses_a","list_seq":9,"since":7,"begun":8}`,
		decode: DecodeComparison, encode: EncodeComparison, write: (*Store).WriteComparison,
		fields: func(value Comparison) Fields { return value.Fields },
	}.check(t)
}

func TestARunThatBeganBeforeTheEpochIsRefused(t *testing.T) {
	_, err := DecodeComparison([]byte(`{"v":1,"session":"ses_a","list_seq":9,"since":7,"begun":-1}`))
	require.Error(t, err)
}

func TestTheEndOfTheLogMakesNoOtherStores(t *testing.T) {
	done := &Compared{LogID: "log-a", RecordsID: "records-a"}
	require.True(t, done.SameStores(Compared{LogID: "log-a", RecordsID: "records-a", LogLast: 7}))
	require.False(t, done.SameStores(Compared{LogID: "log-b", RecordsID: "records-a"}))
	require.False(t, done.SameStores(Compared{LogID: "log-a", RecordsID: "records-b"}))
	require.False(t, (*Compared)(nil).SameStores(*done))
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
