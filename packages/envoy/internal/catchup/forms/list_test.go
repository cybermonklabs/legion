package forms_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	logA = "log-a.1"
	logB = "log-b.2"

	ownWrite    = "11111111111111111111111111111111"
	firstWrite  = "22222222222222222222222222222222"
	beforeWrite = "33333333333333333333333333333333"
	newWrite    = "44444444444444444444444444444444"

	contextA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	contextB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

const plainList = `{"context_id":"` + contextA + `","scope":{"scope":"all","owner":"runtime-a"},
"topics":["notifications.dispatch.a","notifications.dispatch.b"],"list_id":"sign-in-1","rests_on":90102,"sign_in":true,
"left_out":3,"left_out_since":1798387180000,"owner":"runtime-a","came_by":7,
"waiting":{"since":1798387190000,"topics":["notifications.dispatch.w"],"future":[1]},
"taken_off":{"no_right":["notifications.dispatch.y"],"private_project":["notifications.dispatch.x","notifications.dispatch.z"]},
"from":{"log_id":"log-a.1","log_seq":90050,"future":[2]},
"came_back":{"after":90101,"projects":["ALPHA"],"others":true,"future":[3]},"future":{"keep":true}}`

const handedOver = `{"to":"ses_b","since":1798387190000,"of_list":90180,"of_write":"` + firstWrite + `","own_end":false,"future":[4]}`

type fields map[string]string

func with(t *testing.T, body string, changes fields) string {
	t.Helper()
	var all map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(body), &all))
	for name, text := range changes {
		if text == "" {
			delete(all, name)
			continue
		}
		all[name] = json.RawMessage(text)
	}
	out, err := json.Marshal(all)
	require.NoError(t, err)
	return string(out)
}

func quoted(text string) string { return `"` + text + `"` }

type standing struct {
	name string
	body string
	want mailrules.ListEntry
}

func (s standing) first() uint64 {
	if s.want.FirstNumber != 0 {
		return s.want.FirstNumber
	}
	return s.want.Number
}

func (s standing) repeats() bool { return s.want.Kind == "list" || s.want.Kind == "handover" }

func everyKind(t *testing.T) []standing {
	t.Helper()
	entry := func(kind string, change func(*mailrules.ListEntry)) mailrules.ListEntry {
		out := mailrules.ListEntry{LogID: logA, Number: 90211, WriteID: ownWrite, Count: 17, Kind: kind}
		if kind == "handover" {
			out.OfList, out.OfWrite = 90180, firstWrite
		}
		if change != nil {
			change(&out)
		}
		return out
	}
	return []standing{
		{"list", plainList, entry("list", nil)},
		{"renewed list", with(t, plainList, fields{"first_seq": `90180`, "first_write": quoted(firstWrite), "sign_in": `false`}),
			entry("list", func(e *mailrules.ListEntry) { e.FirstNumber, e.FirstWrite = 90180, firstWrite })},
		{"list written back", with(t, plainList, fields{"first_write": quoted(firstWrite), "sign_in": `false`}),
			entry("list", func(e *mailrules.ListEntry) { e.FirstWrite = firstWrite })},
		{"own end", with(t, plainList, fields{"ended": `"session"`, "topics": `[]`}), entry("session_end", nil)},
		{"end by a move", with(t, plainList, fields{"ended": `"move"`, "left_by": `9`}), entry("move_end", nil)},
		{"handover", with(t, plainList, fields{"handover": handedOver}), entry("handover", nil)},
		{"renewed handover", with(t, plainList, fields{"handover": handedOver, "first_seq": `90190`, "first_write": quoted(beforeWrite), "sign_in": `false`}),
			entry("handover", func(e *mailrules.ListEntry) { e.FirstNumber, e.FirstWrite = 90190, beforeWrite })},
		{"handover written back with its first number", with(t, plainList, fields{"handover": handedOver, "first_seq": `90190`}),
			entry("handover", func(e *mailrules.ListEntry) { e.FirstNumber = 90190 })},
		{"handover written back without its list number", with(t, plainList, fields{"handover": strings.Replace(handedOver, `"of_list":90180,`, ``, 1)}),
			entry("handover", func(e *mailrules.ListEntry) { e.OfList = 0 })},
		{"handover of an own end", with(t, plainList, fields{"handover": strings.Replace(handedOver, `"own_end":false`, `"own_end":true`, 1), "topics": `[]`}),
			entry("handover", func(e *mailrules.ListEntry) { e.OwnEnd = true })},
		{"handover of an end by a move", with(t, plainList, fields{"handover": handedOver, "left_by": `9`}),
			entry("handover", func(e *mailrules.ListEntry) { e.BeforeMove = true })},
		{"handover whose topics have ended", with(t, plainList, fields{"handover": handedOver, "topics": ``}),
			entry("handover", func(e *mailrules.ListEntry) { e.TopicsMissing = true })},
	}
}

func decoded(t *testing.T, body string) listentry.List {
	t.Helper()
	list, err := listentry.DecodeList([]byte(body))
	require.NoError(t, err)
	return list
}

func encoded(t *testing.T, list listentry.List) string {
	t.Helper()
	body, err := listentry.EncodeList(list)
	require.NoError(t, err)
	return string(body)
}

func inLog(t *testing.T, seq uint64, entry listentry.Entry) bus.StreamValue {
	t.Helper()
	header, body, err := listentry.Encode(entry)
	require.NoError(t, err)
	var block strings.Builder
	block.WriteString("NATS/1.0\r\n")
	for name, values := range header {
		fmt.Fprintf(&block, "%s: %s\r\n", name, values[0])
	}
	block.WriteString("\r\n")
	return bus.StreamValue{Subject: native.SessionListPrefix + "ses_a", Seq: seq, Header: []byte(block.String()), Data: body}
}

func reread(t *testing.T, copied stores.ListCopy) stores.ListCopy {
	t.Helper()
	copied.RecordsID, copied.LogID = "records-a", logA
	body, err := stores.EncodeListCopy(copied)
	require.NoError(t, err)
	again, err := stores.DecodeListCopy(body)
	require.NoError(t, err)
	return again
}

func TestAnEntryIsTheSameFromTheLogAndFromTheCopy(t *testing.T) {
	for _, row := range everyKind(t) {
		t.Run(row.name, func(t *testing.T) {
			stood := listentry.Entry{Write: ownWrite, Count: 17, WriteBefore: beforeWrite, Before: 90102, List: decoded(t, row.body)}
			landed, held, err := forms.Landed(inLog(t, 90211, stood), logA)
			require.NoError(t, err)
			require.NotNil(t, landed)
			require.Equal(t, row.want, *landed)
			require.Equal(t, beforeWrite, held.WriteBefore)
			require.Equal(t, uint64(90102), held.Before)
			require.JSONEq(t, row.body, encoded(t, held.List))

			kept, err := forms.Kept(*landed, held.List)
			require.NoError(t, err)
			copied := reread(t, stores.ListCopy{Newest: kept})
			finished, err := forms.Finished(copied.Newest, copied.LogID)
			require.NoError(t, err)
			require.Equal(t, *landed, *finished)
			require.JSONEq(t, row.body, string(copied.Newest.List))
			require.Equal(t, row.first(), copied.Newest.FirstSeq)
			require.Equal(t, mailrules.LastListWrite(landed), copied.Newest.FirstWrite)

			restored := mailrules.ReconcileList(mailrules.ReconcileFacts{
				LogID: logA, RecordLogID: logA, LogLast: 90300, Finished: finished, Newest: landed, NewestRead: true,
				Row: mailrules.LogPosition{LogID: logA, LogSeq: 90211}, RowID: ownWrite, AtRow: landed, RowKnown: true,
				Fanout:         mailrules.LogPosition{LogID: logA, LogSeq: 90300},
				RecordsCurrent: true, BackupReached: true, BothStoresChanged: true, AllSlicesPlaced: true,
			})
			require.Equal(t, "no_list", restored.Status, "an entry that both stores hold is not written again")
			require.False(t, restored.Gap)

			if row.want.Kind != "list" {
				return
			}
			base := mailrules.ClassifyListBase(mailrules.ListBaseFacts{
				LogID: logA, LogLast: 90300, Finished: finished, BaseWrite: mailrules.LastListWrite(landed),
				Base: &mailrules.LogPosition{LogID: logA, LogSeq: row.first()},
			})
			require.Equal(t, "take", base.Status, "a program names the first writing of its list")
			require.False(t, base.Gap)
		})
	}
}

func TestWhatDoesNotStandIsNoEntry(t *testing.T) {
	finished, err := forms.Finished(nil, logA)
	require.NoError(t, err)
	require.Nil(t, finished)
	landed, _, err := forms.Landed(bus.StreamValue{}, logA)
	require.NoError(t, err)
	require.Nil(t, landed)
	unfinished, err := forms.Unfinished(nil)
	require.NoError(t, err)
	require.Nil(t, unfinished)
}

func TestADamagedEntryIsRefused(t *testing.T) {
	good := inLog(t, 90211, listentry.Entry{Write: ownWrite, Count: 17, List: decoded(t, plainList)})
	landed, _, err := forms.Landed(good, logA)
	require.NoError(t, err)
	require.NotNil(t, landed)
	for name, damage := range map[string]func(*bus.StreamValue){
		"no headers":      func(v *bus.StreamValue) { v.Header = nil },
		"no NATS headers": func(v *bus.StreamValue) { v.Header = []byte("HTTP/1.1\r\n\r\n") },
		"no id": func(v *bus.StreamValue) {
			v.Header = []byte("NATS/1.0\r\nEnvoy-List-Count: 17\r\nEnvoy-List-Before: 0\r\n\r\n")
		},
		"a body of no list": func(v *bus.StreamValue) { v.Data = []byte(`{}`) },
		"no body":           func(v *bus.StreamValue) { v.Data = nil },
	} {
		t.Run(name, func(t *testing.T) {
			value := good
			damage(&value)
			landed, _, err := forms.Landed(value, logA)
			require.Error(t, err)
			require.Nil(t, landed)
		})
	}
	_, err = forms.Finished(&stores.FinishedList{Seq: 90211, FirstSeq: 90211, Write: ownWrite, FirstWrite: ownWrite, Count: 17, List: json.RawMessage(`{}`)}, logA)
	require.Error(t, err)
	_, err = forms.Unfinished(&stores.WritingList{LogID: logA, Write: ownWrite, Count: 17, Why: "change", List: json.RawMessage(`{}`)})
	require.Error(t, err)
	_, err = forms.Kept(mailrules.ListEntry{LogID: logA, Number: 90211, WriteID: ownWrite, Count: 17, Kind: "list"}, listentry.List{})
	require.Error(t, err)
}

func sent(t *testing.T, write mailrules.ListWrite, list listentry.List) string {
	t.Helper()
	entry := forms.Entry(write, list)
	require.Equal(t, write.After, entry.Before)
	header, body, err := listentry.Encode(entry)
	require.NoError(t, err)
	require.Equal(t, []string{write.Entry.WriteID}, header[listentry.HeaderWrite])
	require.Equal(t, []string{fmt.Sprint(write.Entry.Count)}, header[listentry.HeaderCount])
	require.Equal(t, write.Entry.BeforeID, entry.WriteBefore)
	copied := reread(t, stores.ListCopy{Writing: &stores.WritingList{
		LogID: write.LogID, Write: entry.Write, Count: entry.Count, After: entry.Before, WriteBefore: entry.WriteBefore,
		Why: "renewal", Above: write.Above, Since: 1, List: body,
	}})
	unfinished, err := forms.Unfinished(copied.Writing)
	require.NoError(t, err)
	require.NotNil(t, unfinished)
	require.Equal(t, write, *unfinished)
	return string(body)
}

func TestAnEntryGoesBackAsWhatItWas(t *testing.T) {
	for _, row := range everyKind(t) {
		stored := decoded(t, row.body)

		t.Run(row.name+" for its age", func(t *testing.T) {
			write := mailrules.BeginListWrite(mailrules.NewListWriteFacts{Finished: row.want, LogID: logA, WriteID: newWrite, Kind: row.want.Kind, Renewal: true, LogLast: 90300})
			want := row.body
			if row.repeats() {
				want = with(t, want, fields{"first_seq": fmt.Sprint(row.first()), "first_write": quoted(mailrules.LastListWrite(&row.want)), "sign_in": `false`})
			}
			require.JSONEq(t, want, sent(t, write, forms.Again(stored, write.Entry, logA)))
		})

		t.Run(row.name+" after a loss in the same log", func(t *testing.T) {
			back := mailrules.BeforeListRewrite(mailrules.LandingFacts{
				LogID: logA, RecordLogID: logA, Finished: row.want, LogLast: 90300,
				AtFirst: &mailrules.ListBaseRead{LogID: logA, Number: row.first(), Leader: true, NothingForTenMinutes: true},
			})
			want := with(t, row.body, fields{"first_seq": ``})
			if row.want.Kind == "handover" {
				want = with(t, want, fields{"first_seq": fmt.Sprint(row.first())})
			}
			require.JSONEq(t, want, sent(t, back.Writing, forms.Again(stored, back.Writing.Entry, logA)))
		})

		for _, through := range []uint64{1, 90211} {
			t.Run(fmt.Sprintf("%s after a loss under a new log that shares %d", row.name, through), func(t *testing.T) {
				back := mailrules.BeforeListRewrite(mailrules.LandingFacts{
					LogID: logB, RecordLogID: logB, Finished: row.want, LogLast: 90300, PreviousRead: true, PreviousLogID: logA, Through: through,
				})
				want := with(t, row.body, fields{"first_seq": ``, "came_back": `{"after":0,"projects":["ALPHA"],"others":true,"future":[3]}`})
				if row.want.Kind == "handover" {
					var all map[string]json.RawMessage
					require.NoError(t, json.Unmarshal([]byte(want), &all))
					want = with(t, want, fields{"handover": with(t, string(all["handover"]), fields{"of_list": ``})})
					if through >= row.first() {
						want = with(t, want, fields{"first_seq": fmt.Sprint(row.first())})
					}
				}
				require.JSONEq(t, want, sent(t, back.Writing, forms.Again(stored, back.Writing.Entry, logA)))
			})
		}

		if row.want.Kind != "list" {
			continue
		}
		had := mailrules.ListRights{Projects: []string{"ALPHA"}, Others: 1}
		t.Run(row.name+" with a change of its topics", func(t *testing.T) {
			has := mailrules.ListRights{Projects: []string{"ALPHA", "BETA"}, Others: 1}
			current := forms.Current(row.want, stored, had)
			decision := mailrules.ChangeList(mailrules.ListFacts{Current: &current, LogID: logA, ContextID: contextB, Rights: has, AllSlicesPlaced: true}, mailrules.ListChange{
				Base: &mailrules.LogPosition{LogID: logA, LogSeq: row.first()}, BaseWrite: mailrules.LastListWrite(&row.want),
				Add: []string{"notifications.dispatch.c"}, Remove: []string{"notifications.dispatch.a"}, Saved: []string{"notifications.dispatch.z"},
			}, []mailrules.TopicVerdict{{Topic: "notifications.dispatch.c"}})
			require.Equal(t, "stored", decision.Status)
			first := row.first()
			body := forms.Body(&stored, *decision.List, forms.Author{Scope: json.RawMessage(`{"scope":"all","owner":"runtime-b"}`), Owner: "runtime-b", RestsOn: new(first)})
			require.JSONEq(t, with(t, row.body, fields{
				"context_id": quoted(contextB), "scope": `{"scope":"all","owner":"runtime-b"}`, "owner": `"runtime-b"`,
				"topics":    `["notifications.dispatch.b","notifications.dispatch.c"]`,
				"taken_off": `{"no_right":["notifications.dispatch.y"],"private_project":["notifications.dispatch.x"]}`,
				"came_back": fmt.Sprintf(`{"after":%d,"projects":["ALPHA","BETA"],"others":true,"future":[3]}`, first),
				"rests_on":  fmt.Sprint(first), "sign_in": `false`, "first_seq": ``, "first_write": ``,
			}), encoded(t, body))
		})
		t.Run(row.name+" without a topic that is closed", func(t *testing.T) {
			next := forms.Current(row.want, stored, had)
			next.TopicList = mailrules.TakeOff(next.TopicList, []mailrules.TopicVerdict{{Topic: "notifications.dispatch.b", Reason: "private_project"}})
			body := forms.Body(&stored, next, forms.Author{Scope: stored.Scope, Owner: stored.Owner, RestsOn: stored.RestsOn})
			require.JSONEq(t, with(t, row.body, fields{
				"topics":    `["notifications.dispatch.a"]`,
				"taken_off": `{"no_right":["notifications.dispatch.y"],"private_project":["notifications.dispatch.x","notifications.dispatch.z","notifications.dispatch.b"]}`,
				"sign_in":   `false`, "first_seq": ``, "first_write": ``,
			}), encoded(t, body))
		})
	}
}

func TestAnEndHasNoFirstWriting(t *testing.T) {
	for _, row := range everyKind(t) {
		if row.want.Kind != "list" {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			stored := decoded(t, row.body)
			current := forms.Current(row.want, stored, mailrules.ListRights{Projects: []string{"ALPHA"}, Others: 1})
			decision := mailrules.ChangeList(mailrules.ListFacts{Current: &current, LogID: logA, AllSlicesPlaced: true}, mailrules.ListChange{End: true, ListID: "sign-in-1"}, nil)
			require.True(t, decision.Write)
			body := forms.Body(&stored, *decision.List, forms.Author{Scope: stored.Scope, Owner: stored.Owner, SignIn: stored.SignIn, RestsOn: stored.RestsOn})
			write := mailrules.BeginListWrite(mailrules.NewListWriteFacts{Finished: row.want, LogID: logA, WriteID: newWrite, Kind: decision.List.Kind, LogLast: 90300})
			require.JSONEq(t, with(t, row.body, fields{"ended": `"session"`, "topics": `[]`, "first_seq": ``, "first_write": ``}), sent(t, write, body))
		})
	}
}

func TestASignInOverAHandoverIsAListAgain(t *testing.T) {
	stored := decoded(t, with(t, plainList, fields{"handover": handedOver, "first_seq": `90190`, "first_write": quoted(beforeWrite)}))
	entry := mailrules.ListEntry{LogID: logA, Number: 90211, FirstNumber: 90190, WriteID: ownWrite, FirstWrite: beforeWrite, Count: 17, Kind: "handover", OfList: 90180, OfWrite: firstWrite}
	current := forms.Current(entry, stored, mailrules.ListRights{Projects: []string{"ALPHA"}, Others: 1})
	decision := mailrules.ChangeList(mailrules.ListFacts{Current: &current, LogID: logA, ContextID: contextA, NewListID: "sign-in-2", Rights: current.Rights, AllSlicesPlaced: true},
		mailrules.ListChange{Start: true, Base: &mailrules.LogPosition{LogID: logA, LogSeq: 90180}, BaseWrite: firstWrite}, nil)
	require.Equal(t, "stored", decision.Status)
	body := forms.Body(&stored, *decision.List, forms.Author{Scope: stored.Scope, Owner: stored.Owner, SignIn: true, RestsOn: stored.RestsOn})
	require.JSONEq(t, with(t, plainList, fields{"list_id": `"sign-in-2"`}), encoded(t, body))
}

func TestAListWithoutOneBeforeItHasOnlyWhatItsCallSays(t *testing.T) {
	change := mailrules.ListChange{Start: true, Whole: true, Add: []string{"notifications.dispatch.a", "notifications.dispatch.w"}}
	decision := mailrules.ChangeList(mailrules.ListFacts{LogID: logA, ContextID: contextA, NewListID: "sign-in-1", At: 1798387190000, AllSlicesPlaced: true}, change,
		[]mailrules.TopicVerdict{{Topic: "notifications.dispatch.a"}, {Topic: "notifications.dispatch.w", Later: true}})
	require.Equal(t, "stored", decision.Status)
	author := forms.Author{Scope: json.RawMessage(`{"scope":"all"}`), SignIn: true}
	const want = `{"context_id":"` + contextA + `","scope":{"scope":"all"},"topics":["notifications.dispatch.a"],"list_id":"sign-in-1","rests_on":null,"sign_in":true,
		"taken_off":{},"left_out":0,"waiting":{"since":1798387190000,"topics":["notifications.dispatch.w"]}}`
	require.JSONEq(t, want, encoded(t, forms.Body(nil, *decision.List, author)))

	decision.List.TopicList = mailrules.TopicList{}
	require.JSONEq(t, with(t, want, fields{"topics": `[]`, "waiting": ``}), encoded(t, forms.Body(nil, *decision.List, author)))
}

func TestATopicThatWaitsKeepsTheEarliestTime(t *testing.T) {
	stored := decoded(t, plainList)
	next := forms.Current(mailrules.ListEntry{LogID: logA, Number: 90211, WriteID: ownWrite, Count: 17, Kind: "list"}, stored, mailrules.ListRights{})
	require.Equal(t, []mailrules.WaitingTopic{{Topic: "notifications.dispatch.w", Since: 1798387190000}}, next.Waiting)
	next.Waiting = []mailrules.WaitingTopic{{Topic: "notifications.dispatch.v", Since: 1798387200000}, next.Waiting[0]}
	body := forms.Body(&stored, next, forms.Author{Scope: stored.Scope, Owner: stored.Owner, SignIn: true, RestsOn: stored.RestsOn})
	require.JSONEq(t, with(t, plainList, fields{"waiting": `{"since":1798387190000,"topics":["notifications.dispatch.v","notifications.dispatch.w"],"future":[1]}`}), encoded(t, body))
}

func TestMoreRightsThatNameNoProjectAreStored(t *testing.T) {
	entry := mailrules.ListEntry{LogID: logA, Number: 90211, WriteID: ownWrite, Count: 17, Kind: "list"}
	stored := decoded(t, with(t, plainList, fields{"came_back": ``}))
	current := forms.Current(entry, stored, mailrules.ListRights{Others: 1})
	decision := mailrules.ChangeList(mailrules.ListFacts{Current: &current, LogID: logA, ContextID: contextA, Rights: mailrules.ListRights{Others: 2}, AllSlicesPlaced: true},
		mailrules.ListChange{Base: &mailrules.LogPosition{LogID: logA, LogSeq: 90211}, BaseWrite: ownWrite}, nil)
	require.Equal(t, "stored", decision.Status)
	body := forms.Body(&stored, *decision.List, forms.Author{Scope: stored.Scope, Owner: stored.Owner, SignIn: true, RestsOn: stored.RestsOn})
	require.JSONEq(t, with(t, plainList, fields{"came_back": `{"after":90211,"projects":[],"others":true}`}), encoded(t, body))
}

func TestARowIsNamedByItsNumberAndItsID(t *testing.T) {
	finished := mailrules.ListEntry{LogID: logA, Number: 90211, FirstNumber: 90180, WriteID: ownWrite, FirstWrite: firstWrite, Count: 17, Kind: "list"}
	decide := func(row native.FanoutRow) mailrules.ReconcileDecision {
		at, id := forms.Row(row)
		return mailrules.ReconcileList(mailrules.ReconcileFacts{
			LogID: logA, RecordLogID: logA, LogLast: 90300, Finished: &finished, AtFinished: &finished, Row: at, RowID: id, RowKnown: true,
			Fanout:         forms.Place(native.FanoutPlace{LogID: logA, LogSeq: 90300, MailboxID: "mailboxes", MailboxSeq: 48213, NamedSeq: 90299}),
			RecordsCurrent: true, AllSlicesPlaced: true, Now: 1798525300000,
		})
	}
	row := native.FanoutRow{Copy: 48213, LogID: logA, LogSeq: 90299, List: &native.FanoutListEntry{LogSeq: 90211, WriteID: ownWrite, FirstSeq: 90180, WriteBefore: beforeWrite, LogID: logA}}
	at, id := forms.Row(row)
	require.Equal(t, mailrules.LogPosition{LogID: logA, LogSeq: 90211}, at)
	require.Equal(t, ownWrite, id)
	named := decide(row)
	require.Equal(t, "take", named.Status)
	require.False(t, named.Gap)

	earlier := *row.List
	earlier.LogID = "log-of-then"
	at, id = forms.Row(native.FanoutRow{Copy: 48214, LogID: logA, LogSeq: 90301, List: &earlier})
	require.Equal(t, mailrules.LogPosition{LogID: "log-of-then", LogSeq: 90211}, at)
	require.Equal(t, ownWrite, id)
	then := finished
	then.LogID = "log-of-then"
	kept := mailrules.ReconcileList(mailrules.ReconcileFacts{
		LogID: logA, RecordLogID: logA, LogLast: 90310, Finished: &then, NewestRead: true, Row: at, RowID: id, RowLogID: logA, RowKnown: true,
		Fanout: mailrules.LogPosition{LogID: logA, LogSeq: 90310}, RecordsCurrent: true, AllSlicesPlaced: true, Now: 1798525300000,
	})
	require.Equal(t, "repair", kept.Status)
	require.False(t, kept.Gap, "the gap for the new log is told, and the copy has the list")
	require.Nil(t, kept.WholeWanted)
	require.Zero(t, kept.Above)
	require.Zero(t, kept.NotedListLost)

	other := *row.List
	other.WriteID = newWrite
	row.List = &other
	passed := decide(row)
	require.Equal(t, "repair", passed.Status)
	require.True(t, passed.Gap)

	at, id = forms.Row(native.FanoutRow{Copy: 48213, LogID: logA, LogSeq: 90299})
	require.Empty(t, at)
	require.Empty(t, id)
}

func TestAWholeListIsWantedAboveANumberOfTheCopysLog(t *testing.T) {
	require.Nil(t, forms.Mark(nil, logA))
	require.Equal(t, &mailrules.WholeWanted{Every: true, Since: 5}, forms.Mark(&stores.WholeWanted{Every: true, Since: 5}, logA))

	var old stores.WholeWanted
	require.NoError(t, json.Unmarshal([]byte(`{"above":90230,"since":5,"future":{"keep":true}}`), &old))
	mark := forms.Mark(&old, logA)
	require.Equal(t, &mailrules.WholeWanted{Above: mailrules.LogPosition{LogID: logA, LogSeq: 90230}, Since: 5}, mark)
	mark.Above.LogSeq, mark.Every, mark.Since = 90240, true, 9
	body, err := json.Marshal(forms.StoredMark(&old, mark))
	require.NoError(t, err)
	require.JSONEq(t, `{"above":90240,"every":true,"since":9,"future":{"keep":true}}`, string(body))
	require.Equal(t, uint64(90230), old.Above)

	body, err = json.Marshal(forms.StoredMark(nil, &mailrules.WholeWanted{Every: true, Since: 9}))
	require.NoError(t, err)
	require.JSONEq(t, `{"every":true,"since":9}`, string(body))
	require.Nil(t, forms.StoredMark(&old, nil))
}

func TestAStoredListStaysBelowItsBound(t *testing.T) {
	const last = uint64(9_007_199_254_740_991)
	log := strings.Repeat("l", 97)
	named := 0
	topic := func(bytes int) string {
		named++
		return fmt.Sprintf("notifications.dispatch.%0*d", bytes-len("notifications.dispatch."), named)
	}
	since := int64(last)
	stored := listentry.List{
		ContextID: contextA, Scope: json.RawMessage(`{}`), ListID: strings.Repeat("i", 97), RestsOn: new(last), CameBy: new(last),
		LeftOut: last, LeftOutSince: new(since), Owner: strings.Repeat("o", 64),
		Waiting:  &listentry.Waiting{Since: since, Topics: []string{topic(114)}},
		TakenOff: map[string][]string{},
		From:     &listentry.Position{LogID: log, LogSeq: last},
		CameBack: &listentry.CameBack{After: last},
	}
	for _, reason := range []string{"not_a_topic", "name_of_another_session", "private_lane", "raw_ci", "limited_member", "ci_not_yet", "no_right", "private_project"} {
		stored.TakenOff[reason] = []string{topic(114)}
	}
	for i := range 16 {
		stored.CameBack.Projects = append(stored.CameBack.Projects, fmt.Sprintf("P%09d", i))
	}
	for range 547 - 1 - 8 - 1 {
		stored.Topics = append(stored.Topics, topic(114))
	}
	entry := mailrules.ListEntry{LogID: log, Number: last - 1, FirstNumber: last - 2, WriteID: ownWrite, FirstWrite: firstWrite, Count: last - 1, Kind: "list"}
	rights := mailrules.ListRights{Projects: stored.CameBack.Projects, Others: 1}
	current := forms.Current(entry, stored, rights)
	add := func(topic string) mailrules.ListDecision {
		return mailrules.ChangeList(mailrules.ListFacts{Current: &current, LogID: log, ContextID: contextB, Rights: rights, AllSlicesPlaced: true},
			mailrules.ListChange{Base: &mailrules.LogPosition{LogID: log, LogSeq: last - 2}, BaseWrite: firstWrite, Add: []string{topic}}, []mailrules.TopicVerdict{{Topic: topic}})
	}
	require.Equal(t, "list_too_large", add(topic(115)).Status)
	full := add(topic(114))
	require.Equal(t, "stored", full.Status)

	scope := json.RawMessage(`{"projects":"` + strings.Repeat("p", 16_384-len(`{"projects":""}`)) + `"}`)
	require.Len(t, scope, 16_384)
	body := forms.Body(&stored, *full.List, forms.Author{Scope: scope, Owner: stored.Owner, RestsOn: new(last)})
	require.Less(t, len(encoded(t, forms.Again(body, entry, log))), native.SessionListMaxBytes)

	body.Handover = &listentry.HandoverTo{To: "ses_" + strings.Repeat("s", 196), Since: since, OfList: last, OfWrite: ownWrite}
	body.LeftBy = new(last)
	entry.Kind, entry.OfList, entry.OfWrite = "handover", last, ownWrite
	again := forms.Again(body, entry, log)
	require.NotNil(t, again.FirstSeq)
	require.Less(t, len(encoded(t, again)), native.SessionListMaxBytes)
}
