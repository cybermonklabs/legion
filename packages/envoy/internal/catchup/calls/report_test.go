package calls

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func jsonNames(of reflect.Type, at string) (names []string) {
	switch {
	case of.Kind() == reflect.Pointer || of.Kind() == reflect.Slice:
		return jsonNames(of.Elem(), at)
	case of.Kind() != reflect.Struct:
		return nil
	case of.Implements(reflect.TypeFor[json.Marshaler]()):
		value, _ := of.FieldByName("Value")
		return jsonNames(value.Type, at)
	}
	for i := range of.NumField() {
		field := of.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		names = append(append(names, at+name), jsonNames(field.Type, at+name+".")...)
	}
	return names
}

func TestAnAnswerHasNoFieldForTextTopicOrSender(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		of     reflect.Type
		fields string
	}{
		{reflect.TypeFor[Report](), `status session at mailbox_id log_id
			reasons reasons.code reasons.since reasons.by reasons.change reasons.seq reasons.log_seq reasons.lag_ms reasons.log_behind reasons.session reasons.why reasons.direct_mail reasons_left_out
			mailboxes mailboxes.session mailboxes.place mailboxes.place.seq mailboxes.place.log_seq mailboxes.place.log_id mailboxes.newest mailboxes.waiting mailboxes.waiting_is_least
			mailboxes.log_may_hold_more mailboxes.oldest mailboxes.oldest.session mailboxes.oldest.seq mailboxes.oldest.log_seq mailboxes.oldest.log_id mailboxes.oldest.message_id mailboxes.oldest.first_at
			mailboxes.withheld_newest mailboxes.passed_unseen mailboxes_left_out
			at_host at_host.session at_host.seq at_host.log_seq at_host.log_id at_host.message_id at_host.first_at at_host_left_out
			refused_above_place refused_above_place.seq refused_above_place.notice refused_left_out
			gaps gaps.gap_id gaps.kind gaps.session gaps.mailbox_id gaps.last_lost gaps.since gaps.to gaps.open_start gaps.reason gaps.noted gaps_left_out
			given_again given_again.session given_again.since given_again.given_at given_again.next given_again.to late
			fanout fanout.slice fanout.sessions fanout.passed fanout.log_last fanout.written_at fanout.lag_ms unread`},
		{reflect.TypeFor[Given](), `status given_at from to ends_open by`},
		{reflect.TypeFor[PlaceSet](), `status place place.seq place.log_seq place.log_id`},
	} {
		require.Equal(t, strings.Fields(answer.fields), jsonNames(answer.of, ""), answer.of.String())
	}
}

func TestAnUnreadFactIsNoAbsentOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer any
		want   string
	}{
		{"nothing was read", ReportMailbox{Session: "ses_a"}, `{"session":"ses_a"}`},
		{"there is none", ReportMailbox{Session: "ses_a", Waiting: new(uint64), WaitingIsLeast: new(bool), Oldest: Known[ReportCopy]{Read: true}, PassedUnseen: Known[uint64]{Read: true}},
			`{"session":"ses_a","waiting":0,"waiting_is_least":false,"oldest":null,"passed_unseen":null}`},
		{"a list that was not read", Report{Status: StatusReport}, `{"status":"report"}`},
		{"an empty list", Report{Status: StatusReport, Reasons: []ReportReason{}, Late: new(uint64)}, `{"status":"report","reasons":[],"late":0}`},
	} {
		body, err := json.Marshal(row.answer)
		require.NoError(t, err)
		require.JSONEq(t, row.want, string(body), row.name)
	}
}

func TestWhatRightsHoldBackGoesByTheReadersPlace(t *testing.T) {
	t.Parallel()
	place := func(own, others uint64) mailrules.MailboxNumbers {
		return mailrules.MailboxNumbers{Place: mailrules.Position{Seq: own}, OthersPlace: mailrules.Position{Seq: others}}
	}
	upTo := func(numbers ...uint64) (ranges []mailrules.NumberRange) {
		for _, seq := range numbers {
			ranges = append(ranges, mailrules.NumberRange{From: seq - 1, To: seq})
		}
		return ranges
	}
	unseen := func(seq uint64) *mailrules.UnseenCopy {
		return &mailrules.UnseenCopy{Seq: seq}
	}
	for _, row := range []struct {
		name                   string
		own                    bool
		numbers                mailrules.MailboxNumbers
		withheld               []mailrules.NumberRange
		passed, othersPassed   *mailrules.UnseenCopy
		wantWithheld, wantSeen uint64
	}{
		{"nothing", true, place(5, 0), nil, nil, nil, 0, 0},
		{"above its own place", true, place(5, 9), upTo(3, 7), unseen(3), unseen(8), 7, 3},
		{"at its place", true, place(7, 0), upTo(7), nil, nil, 0, 0},
		{"a replaced one, above one place alone", false, place(5, 9), upTo(7), nil, nil, 0, 0},
		{"a replaced one, above both", false, place(5, 9), upTo(7, 11), nil, nil, 11, 0},
		{"others have handled what it passed unseen", false, place(5, 9), nil, unseen(3), nil, 0, 0},
		{"others passed another one", false, place(5, 9), nil, unseen(3), unseen(8), 0, 8},
		{"it passed one that no other has reached", false, place(9, 5), nil, unseen(7), unseen(4), 0, 7},
	} {
		row.numbers.Withheld, row.numbers.PassedUnseen, row.numbers.OthersPassedUnseen = row.withheld, row.passed, row.othersPassed
		withheld, unseen := heldBack(row.numbers, row.own)
		require.Equal(t, []uint64{row.wantWithheld, row.wantSeen}, []uint64{valueOf(withheld), valueOf(unseen)}, row.name)
	}
}

func TestAMailboxIsReadToItsEndOnlyWhereThePageSaysSo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		stop        mailrules.StretchStop
		open, whole bool
		unread      bool
	}{
		{mailrules.StretchComplete, false, true, false},
		{mailrules.StretchCut, true, false, false},
		{mailrules.StretchFetching, false, false, true},
		{mailrules.StretchUnjudged, false, false, true},
	} {
		got := newPage(t).lists(replacer, recordAt(5), rowOn(5, 9), chains.Run{})
		got.begins(nil)
		got.stop = row.stop
		r := &reporting{unread: map[string]bool{}, mail: &mailCall{caller: Caller{Session: replacer}}}
		box := &reportBox{own: true, open: true}
		box.State = got.at
		require.NoError(t, r.takesPage(box, got, &reading{now: lossNow, first: 1}))
		require.Equal(t, row.open, box.open, row.stop)
		require.Equal(t, []bool{row.whole, row.whole}, []bool{box.drained, box.oldestRead}, row.stop)
		require.Equal(t, row.unread, r.unread[unreadMailboxes], row.stop)
	}
}

func TestACopyOfAHostIsUnreadByTheStoreThatLacksIt(t *testing.T) {
	t.Parallel()
	for why, want := range map[chains.Why]string{chains.ForOld: "old_copy", chains.ForCopy: "mailboxes", chains.ForTime: "mailboxes"} {
		require.Equal(t, want, unreadBy(why), why)
	}
}

func TestEachMoveOfTheReportHasItsOwnNumber(t *testing.T) {
	t.Parallel()
	opened := moveBegan.UnixMilli()
	begins := openMove(8)
	begins.Step, begins.Delete, begins.Change = native.TransferStepAsk, false, nil
	ended := listentry.List{Ended: "move", CameBy: new(uint64(6)), LeftBy: new(uint64(9))}
	for _, row := range []struct {
		name string
		move moveRecord
		last listentry.List
		want mailrules.ReportFacts
	}{
		{"it has left", moveOf(movedAway(7)), listentry.List{}, mailrules.ReportFacts{MoveKnown: true, OnOldPath: true, Move: 7}},
		{"it has come", moveOf(movedHere(7, 40)), listentry.List{CameBy: new(uint64(7))}, mailrules.ReportFacts{MoveKnown: true}},
		{"it moves", moveOf(openMove(8)), listentry.List{}, mailrules.ReportFacts{MoveKnown: true, Moving: true, MoveSince: opened, MovingChange: 8}},
		{"it begins to move", moveOf(begins), listentry.List{}, mailrules.ReportFacts{MoveKnown: true, Moving: true, MoveSince: opened}},
		{"an end has led it away before its record says so", moveOf(openMove(8)), ended,
			mailrules.ReportFacts{MoveKnown: true, OnOldPath: true, Move: 9, Moving: true, MoveSince: opened, MovingChange: 8}},
		{"nobody knows", moveOf(native.Transfer{State: native.TransferUnknown}), listentry.List{}, mailrules.ReportFacts{MoveUnknown: true}},
		{"nobody could read it", moveRecord{state: moveUnread, err: errMoveUnknown}, listentry.List{}, mailrules.ReportFacts{}},
	} {
		var facts mailrules.ReportFacts
		(&reporting{move: row.move}).addsMove(&facts, row.last)
		require.Equal(t, row.want, facts, row.name)
	}
}

func TestTheListOfAnotherSessionIsBeingWrittenSinceItsOwnTime(t *testing.T) {
	t.Parallel()
	other := lists.Examined{LogBehind: 3}
	other.Copy.Writing = &stores.WritingList{Since: lossNow - 1}
	r := &reporting{now: lossNow, mail: &mailCall{}, boxes: []*reportBox{{}}, examined: map[string]lists.Examined{"ses_b": other}}
	require.Contains(t, r.answer().Reasons, ReportReason{Code: "list_writing", Session: "ses_b", Since: new(lossNow - 1), LogBehind: new(uint64(3))})
}

func TestTheLongestReportFitsIntoOneMessage(t *testing.T) {
	t.Parallel()
	const serverMax = 1 << 20
	name := func(i int) string { return fmt.Sprintf("%0200d", i) }
	identity := strings.Repeat("m", native.StreamIDMaxBytes)
	r := &reporting{session: name(0), mail: &mailCall{caller: Caller{Session: name(0)}}, leftOut: new(uint64), atHostLeftOut: new(uint64), examined: map[string]lists.Examined{}}
	for i := range native.SessionMaxMailboxes {
		numbers := mailrules.MailboxNumbers{Place: mailrules.Position{Seq: 1, LogID: identity}, GivenAgain: &mailrules.ReplayStretch{Since: lossNow, GivenAt: lossNow, Next: native.JSONSequenceMax, To: native.JSONSequenceMax}}
		for range 1000 {
			numbers.Gaps = append(numbers.Gaps, mailrules.Gap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: name(i), MailboxID: identity, Since: lossNow})
			numbers.Refused = append(numbers.Refused, mailrules.RefusalReservation{Seq: native.JSONSequenceMax, Notice: newID()})
		}
		numbers.Gaps = append(numbers.Gaps, mailrules.Gap{ID: newID(), Kind: native.SessionMailGapKindLost, Session: name(i), MailboxID: identity, LastLost: native.JSONSequenceMax, Since: lossNow})
		box := &reportBox{own: i == 0, counts: true, noRoom: true, wrong: true, newestGone: true, noted: numbers.Gaps, view: &mailbox{own: i == 0, numbers: numbers}}
		box.Session, box.Behind, box.BehindAt = name(i), &native.FanoutBehind{LogSeq: native.JSONSequenceMax}, time.UnixMilli(lossNow)
		box.slice = &reportSlice{number: i, place: native.FanoutPlace{Stopped: &native.FanoutStop{Since: lossNow, Cause: "records_settings"}}, lag: new(int64(native.JSONSequenceMax))}
		box.slice.sessions = []string{name(i)}
		r.boxes, r.slices = append(r.boxes, box), append(r.slices, box.slice)
	}
	for i := range 1000 {
		r.looks = append(r.looks, openLook{session: name(i), look: mailrules.Look{Since: lossNow}})
		r.examined[name(i)] = lists.Examined{LogBehind: native.JSONSequenceMax, Unchecked: true}
	}
	for range listedMax {
		r.atHost = append(r.atHost, ReportCopy{Session: name(0), Seq: native.JSONSequenceMax, LogSeq: native.JSONSequenceMax, LogID: identity, MessageID: strings.Repeat("a", 64), FirstAt: lossNow})
	}

	got := r.answer()
	body, err := json.Marshal(got)
	require.NoError(t, err)
	require.Less(t, len(body), serverMax*3/4)
	require.Equal(t, []int{listedMax, listedMax}, []int{len(got.Gaps), len(got.RefusedAbovePlace)})
	require.Equal(t, []uint64{3000 - listedMax, uint64(native.SessionMaxMailboxes*1001 - listedMax)}, []uint64{got.ReasonsLeftOut, *got.GapsLeftOut})
	require.Equal(t, []string{native.SessionMailGapKindLost, native.SessionMailGapKindWentBack}, []string{got.Gaps[native.SessionMaxMailboxes-1].Kind, got.Gaps[native.SessionMaxMailboxes].Kind}, "the losses first")
}
