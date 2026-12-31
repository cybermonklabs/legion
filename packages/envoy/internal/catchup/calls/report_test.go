package calls

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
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
			reasons reasons.code reasons.since reasons.by reasons.change reasons.seq reasons.log_seq reasons.lag_ms reasons.log_behind reasons.session reasons.why reasons.direct_mail
			mailboxes mailboxes.session mailboxes.place mailboxes.place.seq mailboxes.place.log_seq mailboxes.place.log_id mailboxes.newest mailboxes.waiting mailboxes.waiting_is_least
			mailboxes.log_may_hold_more mailboxes.oldest mailboxes.oldest.session mailboxes.oldest.seq mailboxes.oldest.log_seq mailboxes.oldest.log_id mailboxes.oldest.message_id mailboxes.oldest.first_at
			mailboxes.withheld_newest mailboxes.passed_unseen mailboxes_left_out
			at_host at_host.session at_host.seq at_host.log_seq at_host.log_id at_host.message_id at_host.first_at at_host_left_out
			refused_above_place refused_above_place.seq refused_above_place.notice refused_left_out
			gaps gaps.gap_id gaps.kind gaps.session gaps.mailbox_id gaps.last_lost gaps.since gaps.to gaps.open_start gaps.reason gaps.noted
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
	at := func(seq uint64) *mailrules.Position { return &mailrules.Position{Seq: seq} }
	place := func(own, others uint64) mailrules.MailboxNumbers {
		return mailrules.MailboxNumbers{Place: *at(own), OthersPlace: *at(others)}
	}
	for _, row := range []struct {
		name                   string
		own                    bool
		numbers                mailrules.MailboxNumbers
		withheld, passed       *mailrules.Position
		othersPassed           *mailrules.Position
		wantWithheld, wantSeen uint64
	}{
		{"nothing", true, place(5, 0), nil, nil, nil, 0, 0},
		{"above its own place", true, place(5, 9), at(7), at(3), at(8), 7, 3},
		{"at its place", true, place(7, 0), at(7), nil, nil, 0, 0},
		{"a replaced one, above one place alone", false, place(5, 9), at(7), nil, nil, 0, 0},
		{"a replaced one, above both", false, place(5, 9), at(10), nil, nil, 10, 0},
		{"others have handled what it passed unseen", false, place(5, 9), nil, at(3), nil, 0, 0},
		{"others passed another one", false, place(5, 9), nil, at(3), at(8), 0, 8},
		{"it passed one that no other has reached", false, place(9, 5), nil, at(7), at(4), 0, 7},
	} {
		row.numbers.WithheldNewest, row.numbers.PassedUnseen, row.numbers.OthersPassedUnseen = row.withheld, row.passed, row.othersPassed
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
