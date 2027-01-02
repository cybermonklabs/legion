package forms_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

const (
	gapA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	gapB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	gapC = "cccccccccccccccccccccccccccccccc"
	gapD = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

	notice = "dddddddddddddddddddddddddddddddd"

	newReason = "word_of_a_newer_build"
)

const fullRecord = `{"v":1,"mailbox_id":"m-1","log_id":"log-a.1","records_id":"records-a","fanout_id":"fanout-a",
"place":{"seq":40,"log_seq":900,"log_id":"log-gone","future":1},
"handled":{"log_id":"log-gone","log_seq":905,"message_id":"message","future":2},
"gaps":[
 {"gap_id":"` + gapA + `","kind":"lost","session":"ses_a","mailbox_id":"m-1","last_lost":39,"since":1798525300000,"open_start":true,"noted":true,"reason":"` + newReason + `","future":3},
 {"gap_id":"` + gapB + `","kind":"went_to","session":"ses_a","mailbox_id":"m-1","since":1798525300001,"to":"ses_b","noted":true,"future":4}],
"passed_unseen":{"seq":38,"told":true,"future":5},
"refused":[{"seq":45,"notice":"` + notice + `","future":6},{"seq":60,"notice":"` + notice + `"}],
"context_id":"` + contextA + `",
"withheld":[[44,44],[47,49]],
"noted_lost":[[41,42],[50,55]],
"must_ask":[{"seq":46,"since":1798525300002,"future":8},{"seq":61,"since":1798525300003}],
"late":[{"seq":37,"log_seq":897,"log_id":"log-gone","given_at":1798525300004,"future":9},{"seq":43,"log_seq":71,"given_at":1798525300005}],
"given_again":{"mailbox_id":"m-1","next":20,"to":30,"since":1798500000000,"given_at":1798525300006,"future":10},
"last_given_again":{"request_id":"request","result":{"given_at":1798525300007},"future":11},
"unfinished":["ses_c"],"stated_records_id":"records-a",
"others_place":{"seq":36,"log_seq":896,"log_id":"log-gone","future":12},
"others_passed_unseen":{"seq":35,"by":"ses_b","future":13},
"maybe_up_to":{"mailbox_id":"m-0","seq":34,"future":14},
"covered_up_to":{"mailbox_id":"m-1","seq":48,"future":17},
"place_set_for":7,"first_list_open":true,"move_lost":7,"former_handled":{"log_id":"log-gone","log_seq":906,"future":16},"future":15}`

func record(t *testing.T, body string) stores.Session {
	t.Helper()
	value, err := stores.DecodeSession([]byte(body))
	require.NoError(t, err)
	return value
}

func recordText(t *testing.T, value stores.Session) string {
	t.Helper()
	body, err := stores.EncodeSession(value)
	require.NoError(t, err)
	return string(body)
}

func gone(seq, logSeq uint64) mailrules.Position {
	return mailrules.Position{Seq: seq, LogID: "log-gone", LogSeq: logSeq}
}

func present(seq, logSeq uint64) mailrules.Position {
	return mailrules.Position{Seq: seq, LogID: logA, LogSeq: logSeq}
}

func TestEachNumberOfARecordComesBack(t *testing.T) {
	t.Parallel()
	stored := record(t, fullRecord)
	numbers, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	require.Equal(t, mailrules.MailboxNumbers{
		MailboxID: "m-1", Place: gone(40, 900), OthersPlace: gone(36, 896), MaybeUpTo: mailrules.MailboxSeq{MailboxID: "m-0", Seq: 34},
		CoveredUpTo: mailrules.MailboxSeq{MailboxID: "m-1", Seq: 48}, FormerHandled: mailrules.LogPosition{LogID: "log-gone", LogSeq: 906},
		Gaps: []mailrules.Gap{
			{ID: gapA, Kind: "lost", Session: "ses_a", MailboxID: "m-1", LastLost: 39, Since: 1798525300000, OpenStart: true, Reason: newReason},
			{ID: gapB, Kind: "went_to", Session: "ses_a", MailboxID: "m-1", Since: 1798525300001, To: "ses_b"},
		},
		Refused:          []mailrules.RefusalReservation{{Seq: 45, Notice: notice}, {Seq: 60, Notice: notice}},
		Late:             []mailrules.LateCopy{{Position: gone(37, 897), GivenAt: 1798525300004}, {Position: present(43, 71), GivenAt: 1798525300005}},
		GivenAgain:       &mailrules.ReplayStretch{Session: "ses_a", MailboxID: "m-1", Next: 20, To: 30, Since: 1798500000000, GivenAt: 1798525300006},
		LastEndedGivenAt: 1798525300007,
		NotedLost:        []mailrules.NumberRange{{From: 41, To: 42}, {From: 50, To: 55}},
		MustAsk:          []mailrules.CopyQuestion{{Seq: 46, Since: 1798525300002}, {Seq: 61, Since: 1798525300003}},
		Withheld:         []mailrules.NumberRange{{From: 44, To: 44}, {From: 47, To: 49}},
		PassedUnseen:     &mailrules.UnseenCopy{Seq: 38, Told: true}, OthersPassedUnseen: &mailrules.UnseenCopy{Seq: 35, By: "ses_b"},
		MoveLost: 7,
	}, numbers)

	require.NoError(t, forms.PutNumbers(&stored, numbers))
	require.JSONEq(t, fullRecord, recordText(t, stored))

	joined, lostList := stored, numbers
	lostList.Gaps = mailrules.AddListBaseGap(numbers.Gaps, mailrules.Gap{ID: gapC, Kind: "lost", Session: "ses_a", MailboxID: "m-1", Since: 1798525400000}, gapD)
	require.NoError(t, forms.PutNumbers(&joined, lostList))
	require.JSONEq(t, with(t, fullRecord, fields{"gaps": `[
 {"gap_id":"` + gapB + `","kind":"went_to","session":"ses_a","mailbox_id":"m-1","since":1798525300001,"to":"ses_b","noted":true,"future":4},
 {"gap_id":"` + gapD + `","kind":"lost","session":"ses_a","mailbox_id":"m-1","last_lost":39,"since":1798525300000,"open_start":true,"noted":true,"reason":"` + newReason + `"}]`,
	}), recordText(t, joined))

	cut := mailrules.RecoverMailbox(numbers, mailrules.MailboxRecoveryFacts{
		MailboxID: "m-2", Parts: []mailrules.MailboxRecoveryPart{{PreviousPart: "1", Before: "1", Through: 45}}, Newest: 45,
		Gap: mailrules.Gap{ID: gapC, Kind: "lost", Session: "ses_a", MailboxID: "m-2", Since: 1798525400000},
	})
	require.True(t, cut.Write)
	require.NoError(t, forms.PutNumbers(&stored, cut.Record))
	require.JSONEq(t, with(t, fullRecord, fields{
		"mailbox_id": `"m-2"`,
		"gaps": `[
 {"gap_id":"` + gapA + `","kind":"lost","session":"ses_a","mailbox_id":"m-1","last_lost":39,"since":1798525300000,"open_start":true,"noted":true,"reason":"` + newReason + `","future":3},
 {"gap_id":"` + gapB + `","kind":"went_to","session":"ses_a","mailbox_id":"m-1","since":1798525300001,"to":"ses_b","noted":true,"future":4},
 {"gap_id":"` + gapC + `","kind":"lost","session":"ses_a","mailbox_id":"m-2","since":1798525400000,"noted":true}]`,
		"refused":     `[{"seq":45,"notice":"` + notice + `","future":6}]`,
		"noted_lost":  `[[41,42]]`,
		"withheld":    `[[44,44]]`,
		"must_ask":    ``,
		"given_again": `{"mailbox_id":"m-2","next":20,"to":30,"since":1798500000000,"given_at":1798525300006,"future":10}`,
		"maybe_up_to": `{"mailbox_id":"m-2","seq":45,"future":14}`, "covered_up_to": ``,
	}), recordText(t, stored))

	empty := mailrules.MailboxNumbers{MailboxID: "m-2", Place: present(48, 99), LastEndedGivenAt: 1798525300007}
	require.NoError(t, forms.PutNumbers(&stored, empty))
	require.JSONEq(t, with(t, fullRecord, fields{
		"mailbox_id": `"m-2"`, "place": `{"seq":48,"log_seq":99,"future":1}`, "gaps": ``, "passed_unseen": ``, "refused": ``, "withheld": ``, "noted_lost": ``,
		"must_ask": ``, "late": ``, "given_again": ``, "others_place": ``, "others_passed_unseen": ``, "maybe_up_to": ``, "covered_up_to": ``, "move_lost": ``, "former_handled": ``,
	}), recordText(t, stored))
	again, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	require.Equal(t, empty, again)
}

// TestACoveredNumberEndsWithTheNextWriteOnceThePlaceHasReachedIt has a place that an older build has moved on.
func TestACoveredNumberEndsWithTheNextWriteOnceThePlaceHasReachedIt(t *testing.T) {
	t.Parallel()
	for place, left := range map[string]string{
		`{"seq":47,"log_seq":907,"log_id":"log-gone","future":1}`: `{"mailbox_id":"m-1","seq":48,"future":17}`,
		`{"seq":48,"log_seq":908,"log_id":"log-gone","future":1}`: ``,
	} {
		stored := record(t, with(t, fullRecord, fields{"place": place}))
		numbers, err := forms.Numbers("ses_a", stored)
		require.NoError(t, err)
		require.NoError(t, forms.PutNumbers(&stored, numbers))
		require.JSONEq(t, with(t, fullRecord, fields{"place": place, "covered_up_to": left}), recordText(t, stored))
	}
}

func TestAnotherUnseenCopyTakesNothingOfTheOlderOne(t *testing.T) {
	t.Parallel()
	stored := record(t, fullRecord)
	numbers, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	numbers.PassedUnseen = &mailrules.UnseenCopy{Seq: 40}
	numbers.OthersPassedUnseen = &mailrules.UnseenCopy{Seq: 35, By: "ses_b", Told: true}
	require.NoError(t, forms.PutNumbers(&stored, numbers))
	require.JSONEq(t, with(t, fullRecord, fields{
		"passed_unseen": `{"seq":40}`, "others_passed_unseen": `{"seq":35,"by":"ses_b","told":true,"future":13}`,
	}), recordText(t, stored))
}

func TestARefusalThatIsToldNeedsNoSecondWrite(t *testing.T) {
	t.Parallel()
	const told = `[{"seq":45,"notice":"` + notice + `","future":6},{"seq":60,"notice":"` + notice + `","told":true}]`
	stored := record(t, with(t, fullRecord, fields{"refused": told}))
	numbers, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	judge := func(seq uint64) string {
		return mailrules.JudgeRefusal(mailrules.RefusalFacts{
			MailboxID: numbers.MailboxID, Session: "ses_a", Read: true, Place: numbers.Place.Seq, Newest: 60, CopyState: "unread", Reservations: numbers.Refused,
		}, "m-1", seq, notice).Status
	}
	require.Equal(t, "refused", judge(60))
	require.Equal(t, "reserved", judge(45))

	numbers.Refused[0].Told = true
	require.NoError(t, forms.PutNumbers(&stored, numbers))
	require.JSONEq(t, with(t, fullRecord, fields{"refused": `[{"seq":45,"notice":"` + notice + `","told":true,"future":6},{"seq":60,"notice":"` + notice + `","told":true}]`}), recordText(t, stored))
	numbers, err = forms.Numbers("ses_a", record(t, recordText(t, stored)))
	require.NoError(t, err)
	require.Equal(t, "refused", judge(45))
}

func TestANumberKeepsTheLogUnderWhichItCounts(t *testing.T) {
	t.Parallel()
	stored := record(t, fullRecord)
	numbers, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	stored.LogID = "log-gone"
	require.NoError(t, forms.PutNumbers(&stored, numbers))
	require.JSONEq(t, with(t, fullRecord, fields{
		"log_id":       `"log-gone"`,
		"place":        `{"seq":40,"log_seq":900,"future":1}`,
		"late":         `[{"seq":37,"log_seq":897,"given_at":1798525300004,"future":9},{"seq":43,"log_seq":71,"log_id":"log-a.1","given_at":1798525300005}]`,
		"others_place": `{"seq":36,"log_seq":896,"future":12}`,
	}), recordText(t, stored))
	again, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	require.Equal(t, numbers, again)
}

func TestARecordWithoutACopyHasNoNumbers(t *testing.T) {
	t.Parallel()
	const body = `{"v":1,"mailbox_id":"m-1","log_id":"log-a.1","records_id":"records-a","fanout_id":"fanout-a","place":{"seq":0,"log_seq":0}}`
	stored := record(t, body)
	numbers, err := forms.Numbers("ses_a", stored)
	require.NoError(t, err)
	require.Equal(t, mailrules.MailboxNumbers{MailboxID: "m-1", Place: present(0, 0)}, numbers)
	require.NoError(t, forms.PutNumbers(&stored, numbers))
	require.JSONEq(t, body, recordText(t, stored))

	numbers.Place = gone(0, 0)
	require.NoError(t, forms.PutNumbers(&stored, numbers))
	require.JSONEq(t, body, recordText(t, stored))
}

func TestANameLeavesTheRecordByTheRuleOfTwoLooks(t *testing.T) {
	t.Parallel()
	const first = int64(1_798_525_300_010)
	stored := record(t, with(t, fullRecord, fields{"unfinished": `["ses_c","ses_d","ses_e"]`}))
	untouched := recordText(t, stored)
	says := func(unfinished, leaving string) {
		t.Helper()
		require.JSONEq(t, with(t, fullRecord, fields{"unfinished": unfinished, "leaving": leaving}), recordText(t, stored))
	}
	require.False(t, forms.LeaveUnfinished(&stored, map[string]bool{"ses_c": false, "ses_d": false}, first))
	require.Equal(t, untouched, recordText(t, stored))

	look := map[string]bool{"ses_c": true, "ses_d": false, "ses_e": true}
	read := stored
	require.True(t, forms.LeaveUnfinished(&stored, look, first))
	says(`["ses_c","ses_d","ses_e"]`, `{"since":1798525300010,"at":[0,2]}`)
	require.Equal(t, untouched, recordText(t, read), "the record that was read stays as it was")
	require.False(t, forms.LeaveUnfinished(&stored, look, first+59_999))

	stored = record(t, with(t, recordText(t, stored), fields{"leaving": `{"since":1798525300010,"at":[0,2],"future":16}`}))
	forms.PutUnfinished(&stored, []string{"ses_c", "ses_f"})
	says(`["ses_c","ses_d","ses_e","ses_f"]`, `{"since":1798525300010,"at":[2],"future":16}`)

	require.True(t, forms.LeaveUnfinished(&stored, look, first+60_000))
	says(`["ses_c","ses_d","ses_f"]`, `{"since":1798525360010,"at":[0]}`)
	forms.PutUnfinished(&stored, []string{"ses_c"})
	says(`["ses_c","ses_d","ses_f"]`, "")

	require.True(t, forms.LeaveUnfinished(&stored, map[string]bool{"ses_f": true}, first))
	forms.DropUnfinished(&stored, []string{"ses_z"})
	says(`["ses_c","ses_d","ses_f"]`, `{"since":1798525300010,"at":[2]}`)
	forms.DropUnfinished(&stored, []string{"ses_c"})
	says(`["ses_d","ses_f"]`, "")
}

func TestADamagedNumberLeavesTheRecordAlone(t *testing.T) {
	t.Parallel()
	good := record(t, fullRecord)
	numbers, err := forms.Numbers("ses_a", good)
	require.NoError(t, err)
	for name, damage := range map[string]func(*stores.Session, json.RawMessage){
		"gaps":                 func(r *stores.Session, raw json.RawMessage) { r.Gaps = raw },
		"passed_unseen":        func(r *stores.Session, raw json.RawMessage) { r.PassedUnseen = raw },
		"refused":              func(r *stores.Session, raw json.RawMessage) { r.Refused = raw },
		"must_ask":             func(r *stores.Session, raw json.RawMessage) { r.MustAsk = raw },
		"late":                 func(r *stores.Session, raw json.RawMessage) { r.Late = raw },
		"given_again":          func(r *stores.Session, raw json.RawMessage) { r.GivenAgain = raw },
		"others_place":         func(r *stores.Session, raw json.RawMessage) { r.OthersPlace = raw },
		"others_passed_unseen": func(r *stores.Session, raw json.RawMessage) { r.OthersPassedUnseen = raw },
		"maybe_up_to":          func(r *stores.Session, raw json.RawMessage) { r.MaybeUpTo = raw },
		"covered_up_to":        func(r *stores.Session, raw json.RawMessage) { r.CoveredUpTo = raw },
		"former_handled":       func(r *stores.Session, raw json.RawMessage) { r.FormerHandled = raw },
	} {
		t.Run(name, func(t *testing.T) {
			damaged := good
			damage(&damaged, json.RawMessage(`"none"`))
			_, err := forms.Numbers("ses_a", damaged)
			require.ErrorContains(t, err, name)
			before := damaged
			changed := numbers
			changed.MailboxID, changed.CoveredUpTo.MailboxID, changed.Place = "m-2", "m-2", present(41, 72)
			require.ErrorContains(t, forms.PutNumbers(&damaged, changed), name)
			require.Equal(t, before, damaged)
		})
	}
}
