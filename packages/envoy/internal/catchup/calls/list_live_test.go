//go:build natslive

package calls

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	ownTopic    = "notifications.dispatch.issue.ALPHA.>"
	otherTopic  = "notifications.dispatch.issue.ALPHA-7.>"
	publicTopic = "notifications.dispatch.issue.BETA.>"
)

func TestASignInWritesItsPresenceOnlyBeforeItsList(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	written := 0
	ask := func(p *replica, scope native.CanonicalScope, request native.SessionListRequest, write func() error) (native.SessionListResult, error) {
		return p.calls.List(r.context(), p.conn, callerOf(t, session, scope), request, func(context.Context) error {
			written++
			return write()
		})
	}
	good := func() error { return nil }

	none, err := ask(r.replica, fullScope, startOn(nil), good)
	require.NoError(t, err)
	require.Equal(t, native.SessionListStatusNoList, none.Status)
	require.Zero(t, written, "no_list writes no presence")

	whole := wholeAfter(none, nil, ownTopic)
	whole.NewSession = true
	refused := errors.New("the presence is not confirmed")
	_, err = ask(r.replica, fullScope, whole, func() error { return refused })
	require.ErrorIs(t, err, refused)
	require.Equal(t, 1, written)
	require.False(t, r.hasEntry(session))
	require.Zero(t, r.record(session))
	require.Zero(t, r.copy(session))

	first, err := ask(r.replica, fullScope, whole, func() error {
		require.False(t, r.hasEntry(session))
		require.Zero(t, r.record(session))
		require.Zero(t, r.copy(session))
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, native.SessionListStatusStored, first.Status)
	require.Equal(t, 2, written)

	changed, err := ask(r.replica, fullScope, startOn(nil), good)
	require.NoError(t, err)
	require.Equal(t, native.SessionListStatusChanged, changed.Status)
	require.Equal(t, 2, written, "changed writes no presence")

	base := &first.List.SessionListBase
	overtaken, err := ask(r.replica, fullScope, startOn(base), func() error {
		base = &r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: base, Add: []string{otherTopic}}).List.SessionListBase
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, native.SessionListStatusChanged, overtaken.Status)
	require.Equal(t, *base, overtaken.List.SessionListBase)
	require.Equal(t, 3, written, "one request writes one presence")

	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], recordsBucket+"session."+session)
	relay.Arm(100)
	other := fullScope
	other.Projects = []string{"ALPHA", "BETA"}
	_, err = ask(r.startReplica(relay.URL()), other, startOn(base), good)
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.Equal(t, 4, written)
	require.NotZero(t, relay.Sent())
	seq, _ := r.entry(session)
	require.Equal(t, base.ListSeq, seq, "no list before the record has the rights")
	require.Nil(t, r.copy(session).Writing)
}

func TestEachTakenListHasANewNumber(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	first := r.signIn(session, ownTopic)
	second := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &first.SessionListBase}).List
	require.Greater(t, second.ListSeq, first.ListSeq)
	require.NotEqual(t, first.Write, second.Write)
	require.Equal(t, first.Topics, second.Topics)
	require.Equal(t, first.ListID, second.ListID)

	older := r.ask(session, native.SessionListStatusChanged, native.SessionListRequest{Base: &first.SessionListBase, Remove: []string{ownTopic}})
	require.Equal(t, second, older.List)
	require.Nil(t, older.Gap)

	third := r.ask(session, native.SessionListStatusStored, startOn(&second.SessionListBase)).List
	require.Greater(t, third.ListSeq, second.ListSeq)
	require.NotEqual(t, second.ListID, third.ListID)
	seq, entry := r.entry(session)
	require.Equal(t, third.ListSeq, seq)
	require.True(t, entry.List.SignIn)
	require.Equal(t, second.ListSeq, *entry.List.RestsOn)
}

func TestTwoChangesOnOneBaseGiveOneStored(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	base := &r.signIn(session, ownTopic).SessionListBase
	type outcome struct {
		result native.SessionListResult
		err    error
	}
	outcomes := make(chan outcome, 2)
	topics := []string{otherTopic, "notifications.dispatch.issue.ALPHA-8.>"}
	for i, p := range []*replica{r.replica, r.startReplica(r.cluster.URLs()[1])} {
		go func() {
			result, err := p.calls.List(r.context(), p.conn, callerOf(t, session, fullScope), native.SessionListRequest{Base: base, Add: topics[i : i+1]}, noPresence)
			outcomes <- outcome{result, err}
		}()
	}
	var stored *native.SessionList
	for range topics {
		got := testwait.Receive(t, "an answer to each change", outcomes)
		var again *lists.TryAgain
		switch {
		case got.err != nil:
			require.ErrorAs(t, got.err, &again)
		case got.result.Status == native.SessionListStatusStored:
			require.Nil(t, stored, "both changes were taken")
			stored = got.result.List
		default:
			require.Equal(t, native.SessionListStatusChanged, got.result.Status)
		}
	}
	require.NotNil(t, stored)
	require.Equal(t, stored, r.ask(session, native.SessionListStatusChanged, native.SessionListRequest{Base: base}).List)
}

// Any client can have a message stored whose header nobody can decode, and the log keeps it like any other.
func TestASessionGoesOnBesideABrokenHeader(t *testing.T) {
	r := startRig(t)
	const session, other = "ses_a", "ses_b"
	foreign := r.putBrokenHeader("notifications.github.acme.web.push", "{}")
	require.Equal(t, uint64(1), foreign, "a start reads the first number of its thousand")
	base := r.signIn(session, ownTopic).SessionListBase

	t.Run("a start with one at the first number of its thousand", func(t *testing.T) {
		got, err := r.try(session, startOn(&base))
		require.NoError(t, err)
		require.Equal(t, native.SessionListStatusStored, got.Status)
	})
	t.Run("a base that names one of somebody else", func(t *testing.T) {
		lost := native.SessionListBase{LogID: base.LogID, ListSeq: foreign, Write: ownWrite}
		got, err := r.try(session, native.SessionListRequest{Base: &lost, Add: []string{otherTopic}})
		require.NoError(t, err)
		require.Equal(t, native.SessionListStatusChanged, got.Status)
		require.NotNil(t, got.Gap)
		require.Len(t, r.gaps(session), 1)
	})
	t.Run("a base that names a list of the session itself", func(t *testing.T) {
		own := native.SessionListBase{LogID: base.LogID, ListSeq: r.putBrokenHeader(native.SessionListPrefix+other, "{}"), Write: ownWrite}
		r.plant(other, listentry.List{
			ContextID: callerOf(t, other, fullScope).ContextID, Scope: textOf(t, fullScope),
			ListID: newID(), Topics: []string{ownTopic}, TakenOff: map[string][]string{},
		})
		_, err := r.try(other, native.SessionListRequest{Base: &own, Add: []string{otherTopic}})
		var again *lists.TryAgain
		require.ErrorAs(t, err, &again)
		require.Equal(t, "a number of the log was not read", again.Why)
		require.Empty(t, r.gaps(other))
	})
}

func TestALostBaseComesWithItsGap(t *testing.T) {
	r := startRig(t)
	heldGap := func(session string, shown *native.SessionMailPageGap) {
		t.Helper()
		require.NotNil(t, shown)
		held := r.gaps(session)
		require.Len(t, held, 1)
		require.Equal(t, held[0].ID, shown.GapID)
		require.Equal(t, native.SessionMailGapKindLost, shown.Kind)
		require.Equal(t, session, shown.Session)
		require.Equal(t, mailIdentity, shown.MailboxID)
		require.Equal(t, uint64(held[0].Since), shown.Since)
		require.True(t, shown.OpenStart)
	}

	const other = "ses_a"
	list := r.signIn(other, ownTopic)
	require.Empty(t, r.gaps(other))
	lost := native.SessionListBase{LogID: list.LogID, ListSeq: list.ListSeq, Write: ownWrite}
	first := r.ask(other, native.SessionListStatusChanged, startOn(&lost))
	heldGap(other, first.Gap)
	second := r.ask(other, native.SessionListStatusChanged, native.SessionListRequest{Base: &lost, Add: []string{otherTopic}})
	heldGap(other, second.Gap)
	require.Nil(t, r.ask(other, native.SessionListStatusStored, startOn(&list.SessionListBase)).Gap, "this base is not lost")

	const both = "ses_b"
	older := r.signIn(both, ownTopic)
	r.fill(5)
	newer := native.SessionListBase{LogID: older.LogID, ListSeq: older.ListSeq + 3, Write: ownWrite}
	none := r.ask(both, native.SessionListStatusNoList, startOn(&newer))
	require.Nil(t, none.Gap)
	require.Len(t, r.gaps(both), 1)
	stored := r.ask(both, native.SessionListStatusStored, wholeAfter(none, &newer, otherTopic))
	heldGap(both, stored.Gap)
	require.Greater(t, stored.List.ListSeq, newer.ListSeq)
	require.Equal(t, []string{otherTopic}, stored.List.Topics)
	require.Nil(t, r.copy(both).WholeWanted)
	require.Nil(t, r.ask(both, native.SessionListStatusStored, native.SessionListRequest{Base: &stored.List.SessionListBase}).Gap)
}

func TestABaseAtANotedNumberComesWithItsGap(t *testing.T) {
	for _, loss := range []struct {
		name  string
		needs func(r *rig, session string, row native.FanoutRow) native.SessionListBase
		whole bool
	}{
		{"fan-out has read a list that both stores lost", (*rig).readsALostList, true},
		{"the list stands again in the log at a higher number", (*rig).listStandsAgain, false},
		{"the list left the log by its age", (*rig).listAges, true},
	} {
		t.Run(loss.name, func(t *testing.T) {
			r := startRig(t)
			const session = "ses_a"
			r.signIn(session, ownTopic)
			base := loss.needs(r, session, native.FanoutRow{})
			require.NoError(t, r.calls.settings.Keeper.Compare(r.context(), r.store, session))
			require.Len(t, r.gaps(session), 1)
			record := r.record(session)
			require.Contains(t, []uint64{record.NotedListLost, record.NotedListAgain}, base.ListSeq)
			r.changeRecord(session, func(record *stores.Session) { record.Gaps = nil })

			var shown *native.SessionMailPageGap
			if loss.whole {
				none := r.ask(session, native.SessionListStatusNoList, startOn(&base))
				shown = r.ask(session, native.SessionListStatusStored, wholeAfter(none, &base, otherTopic)).Gap
			} else {
				shown = r.ask(session, native.SessionListStatusChanged, startOn(&base)).Gap
			}
			held := r.gaps(session)
			require.Len(t, held, 1)
			require.NotNil(t, shown, "a program that names a lost list hears of it at each call")
			require.Equal(t, held[0].ID, shown.GapID)
		})
	}
}

func TestAWantedWholeListComesWithItsGap(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.signIn(session, ownTopic)
	since := r.clock.Now().Add(-time.Hour).UnixMilli()
	r.changeCopy(session, func(copied *stores.ListCopy) { copied.WholeWanted = &stores.WholeWanted{Every: true, Since: since} })
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	require.Empty(t, r.gaps(session))
	stored := r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, otherTopic))
	require.NotNil(t, stored.Gap, "no list of this program was lost, and mail can be missing all the same")
	require.Equal(t, uint64(since), stored.Gap.Since)
	held := r.gaps(session)
	require.Len(t, held, 1)
	require.Equal(t, held[0].ID, stored.Gap.GapID)
	require.Nil(t, r.copy(session).WholeWanted)
}

func TestAWholeListUndoesNoEnd(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	require.Empty(t, none.LastWrite)
	held := wholeAfter(none, nil, ownTopic)
	list := r.ask(session, native.SessionListStatusStored, held).List
	r.ask(session, native.SessionListStatusEnded, native.SessionListRequest{End: list.ListID})
	seq, end := r.entry(session)

	late := r.ask(session, native.SessionListStatusNoList, held)
	require.Equal(t, end.Write, late.LastWrite)
	after, _ := r.entry(session)
	require.Equal(t, seq, after, "a whole list from before the end is not taken")

	resumed := r.ask(session, native.SessionListStatusNoList, startOn(&list.SessionListBase))
	require.Equal(t, end.Write, resumed.LastWrite)
	again := r.ask(session, native.SessionListStatusStored, wholeAfter(resumed, &list.SessionListBase, otherTopic)).List
	require.Equal(t, []string{otherTopic}, again.Topics)
	require.NotEqual(t, list.ListID, again.ListID)
	require.Equal(t, again.SessionListBase, r.ask(session, native.SessionListStatusChanged, wholeAfter(resumed, &list.SessionListBase, ownTopic)).List.SessionListBase)

	const moved = "ses_b"
	none = r.ask(moved, native.SessionListStatusNoList, startOn(nil))
	require.Zero(t, none.CameBy)
	held = wholeAfter(none, nil, ownTopic)
	r.moved(moved, movedHere(7, 0))
	stay := r.ask(moved, native.SessionListStatusNoList, held)
	require.Equal(t, uint64(7), stay.CameBy)
	require.False(t, r.hasEntry(moved), "a whole list of an earlier stay is not taken")
	require.Equal(t, uint64(7), r.ask(moved, native.SessionListStatusStored, wholeAfter(stay, nil, ownTopic)).List.CameBy)
}

func wideTopics(n int) []string {
	topics := make([]string, n)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.dispatch.issue.ALPHA-%d.%s", i+1, strings.Repeat("x", 170))
	}
	return topics
}

func TestAWholeListWithoutRoomNamesEachTopic(t *testing.T) {
	r := startRig(t)
	const waits = "notifications.dispatch.issue.BETA-1.>"
	asked := wideTopics(400)
	noRoom := "notifications.dispatch.issue.BETA-2222." + strings.Repeat("x", 170)
	none := r.ask("ses_a", native.SessionListStatusNoList, startOn(nil))
	got := r.ask("ses_a", native.SessionListStatusStored, wholeAfter(none, nil, append(append([]string{waits}, asked...), noRoom)...))

	fit := len(got.List.Topics)
	require.Greater(t, fit, 200)
	require.Less(t, fit, len(asked))
	require.Equal(t, asked[:fit], got.List.Topics)
	require.Equal(t, []string{waits}, got.Later.Topics)
	var refused []string
	for _, each := range got.Refused {
		require.Equal(t, "list_full", each.Reason)
		refused = append(refused, each.Topic)
	}
	require.Equal(t, append(asked[fit:len(asked):len(asked)], noRoom), refused)
	_, entry := r.entry("ses_a")
	require.Equal(t, []string{waits}, entry.List.Waiting.Topics)

	base := &got.List.SessionListBase
	_, err := r.try("ses_a", native.SessionListRequest{Base: base, Add: asked[fit:]})
	var tooLarge *Refused
	require.ErrorAs(t, err, &tooLarge)
	require.Equal(t, native.SessionCallRefusalListTooLarge, tooLarge.Code)
	seq, _ := r.entry("ses_a")
	require.Equal(t, base.ListSeq, seq, "the list before stays in force")
}

func TestAWaitingTopicBringsItsGap(t *testing.T) {
	r := startRig(t)
	const known, fresh = "ses_a", "ses_b"
	r.ask(known, native.SessionListStatusEnded, native.SessionListRequest{End: r.signIn(known, ownTopic).ListID})
	none := r.ask(known, native.SessionListStatusNoList, startOn(nil))
	r.advance(time.Minute)
	whole := r.ask(known, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic, publicTopic))
	require.Equal(t, []string{publicTopic}, whole.Later.Topics)
	require.Equal(t, []string{ownTopic}, whole.List.Topics)
	_, entry := r.entry(known)
	since := entry.List.Waiting.Since
	require.Empty(t, r.gaps(known))
	first := r.signIn(fresh, publicTopic)
	require.Empty(t, first.Topics)

	r.advance(time.Hour)
	r.listsPrivate()
	add := func(base *native.SessionList) native.SessionListRequest {
		return native.SessionListRequest{Base: &base.SessionListBase, Add: []string{publicTopic}}
	}
	require.Contains(t, r.ask(known, native.SessionListStatusStored, add(whole.List)).List.Topics, publicTopic)
	gaps := r.gaps(known)
	require.Len(t, gaps, 1)
	require.Equal(t, since, gaps[0].Since)
	require.False(t, gaps[0].OpenStart)
	require.Contains(t, r.ask(fresh, native.SessionListStatusStored, add(first)).List.Topics, publicTopic)
	require.Empty(t, r.gaps(fresh), "no mail of a new session came before its first list")
}

func TestAWaitingTopicOfALostListCountsFromTheNextWholeList(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	r.ask(session, native.SessionListStatusEnded, native.SessionListRequest{End: r.signIn(session, ownTopic).ListID})
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	older := r.copy(session)
	r.advance(time.Minute)
	lost := r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic, publicTopic)).List
	seq, entry := r.entry(session)
	require.Equal(t, []string{publicTopic}, entry.List.Waiting.Topics)

	require.NoError(t, r.js.DeleteMsg(bus.Stream, seq))
	r.changeCopy(session, func(copied *stores.ListCopy) { *copied = older })
	r.advance(time.Hour)
	none = r.ask(session, native.SessionListStatusNoList, startOn(&lost.SessionListBase))
	asked := r.clock.Now().UnixMilli()
	second := r.ask(session, native.SessionListStatusStored, wholeAfter(none, &lost.SessionListBase, ownTopic, publicTopic))
	require.NotNil(t, second.Gap, "the loss of the first whole list")
	require.Equal(t, []string{publicTopic}, second.Later.Topics)
	_, entry = r.entry(session)
	require.Equal(t, []string{publicTopic}, entry.List.Waiting.Topics)
	since := entry.List.Waiting.Since
	require.GreaterOrEqual(t, since, asked, "the topic waits since the second whole list")
	r.changeRecord(session, func(record *stores.Session) {
		record.Gaps = nil
		delete(record.Fields, "gaps")
	})

	r.advance(time.Hour)
	r.listsPrivate()
	alone := native.SessionListRequest{Base: &second.List.SessionListBase, Add: []string{publicTopic}}
	require.Contains(t, r.ask(session, native.SessionListStatusStored, alone).List.Topics, publicTopic)
	gaps := r.gaps(session)
	require.Len(t, gaps, 1)
	require.Equal(t, since, gaps[0].Since)
	require.False(t, gaps[0].OpenStart)
}

func TestASessionThatWasAwayForLongHearsOfItOnce(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	require.Empty(t, r.gaps(session))
	list := r.ask(session, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
	require.Nil(t, list.Gap, "the page tells it")
	gaps := r.gaps(session)
	require.Len(t, gaps, 1)
	require.True(t, gaps[0].OpenStart)
	r.ask(session, native.SessionListStatusStored, startOn(&list.List.SessionListBase))
	require.Equal(t, gaps, r.gaps(session))
}

func TestANameThatCannotBeJudgedKeepsNobodyOut(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	request := wholeAfter(none, nil, ownTopic)
	request.Replaces = []string{"ses_c", "ses_b"}
	got := r.ask(session, native.SessionListStatusStored, request)
	require.Len(t, got.Replaced, 2)
	for _, name := range request.Replaces {
		require.Equal(t, native.SessionReplacedStatusTryAgain, got.Replaced[name].Status)
	}
	record := r.record(session)
	require.Equal(t, request.Replaces, record.Unfinished)
	require.Equal(t, recordsID, record.StatedRecordsID)

	repeat := native.SessionListRequest{Base: &got.List.SessionListBase, Replaces: []string{"ses_b"}}
	require.Len(t, r.ask(session, native.SessionListStatusStored, repeat).Replaced, 1)
	require.Equal(t, record.Unfinished, r.record(session).Unfinished)
	_, entry := r.entry(session)
	require.False(t, entry.List.SignIn, "the repeat is no new sign-in")
}

func TestTheNewestNamesCountOverAllRequests(t *testing.T) {
	r := startRig(t)
	const session, newest = "ses_a", "ses_newest"
	base := &r.signIn(session, ownTopic).SessionListBase
	earlier := make([]string, 1000)
	for i := range earlier {
		earlier[i] = fmt.Sprintf("ses_%d", len(earlier)-i)
	}
	first := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: base, Replaces: earlier})
	require.Zero(t, first.List.LeftOut)
	require.Equal(t, earlier, r.record(session).Unfinished)
	names := r.replaced(session).Sessions
	require.Len(t, names, len(earlier))
	since := names[0].Since

	r.advance(time.Minute)
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], recordsBucket+"session."+session)
	relay.Arm(100)
	request := native.SessionListRequest{Base: &first.List.SessionListBase, Replaces: []string{newest}}
	r.startReplica(relay.URL()).refuses(session, request)
	require.NotZero(t, relay.Sent())
	require.Equal(t, newest, r.replaced(session).Sessions[0].Session)
	require.Equal(t, earlier, r.record(session).Unfinished, "the call stopped between its two writes")

	for range 2 {
		got := r.ask(session, native.SessionListStatusStored, request).List
		require.EqualValues(t, 1, got.LeftOut)
		require.EqualValues(t, since, got.LeftOutSince)
		require.Equal(t, append(slices.Clone(earlier[:999]), newest), r.record(session).Unfinished)
		request.Base = &got.SessionListBase
	}
	later := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: request.Base}).List
	require.EqualValues(t, 1, later.LeftOut, "each later list says it too")
}

func TestANameTooLongForAKeyIsUnknown(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	longest := strings.Repeat("s", 200)
	tooLong := longest + "s"
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	request := wholeAfter(none, nil, ownTopic)
	request.Replaces = []string{tooLong, longest}
	got := r.ask(session, native.SessionListStatusStored, request)
	require.Len(t, got.Replaced, 2)
	require.Equal(t, native.SessionReplaced{Status: native.SessionReplacedStatusUnknown}, got.Replaced[tooLong])
	require.Equal(t, native.SessionReplacedStatusTryAgain, got.Replaced[longest].Status)
	require.Equal(t, []string{longest}, r.record(session).Unfinished)
	names := r.replaced(session).Sessions
	require.Len(t, names, 1)
	require.Equal(t, longest, names[0].Session)
	require.Equal(t, native.HeartbeatMailStateKnown, r.stands(session).State)
}

func TestAClosedValueTakesNoNameAndTheListIsStored(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
	r.put(recordsBucket+"replaced."+session, []byte(`{"v":1,"sessions":[{"session":"ses_b","since":1}],"left_out":0,"closed_at":7}`))
	closed := r.replaced(session)
	request := wholeAfter(none, nil, ownTopic)
	request.Replaces = []string{"ses_c", "ses_b"}
	got := r.ask(session, native.SessionListStatusStored, request)
	require.Equal(t, []string{ownTopic}, got.List.Topics)
	require.Len(t, got.Replaced, 2)
	for _, name := range request.Replaces {
		require.Equal(t, native.SessionReplacedStatusTryAgain, got.Replaced[name].Status)
	}
	require.Equal(t, closed, r.replaced(session))
	require.Equal(t, request.Replaces, r.record(session).Unfinished)

	next := native.SessionListRequest{Base: &got.List.SessionListBase, Replaces: []string{"ses_d"}}
	r.ask(session, native.SessionListStatusStored, next)
	require.Equal(t, closed, r.replaced(session))
	require.Equal(t, []string{"ses_c", "ses_b", "ses_d"}, r.record(session).Unfinished)
}

func TestAnUnfinishedNameStaysWhereItsValueIsGone(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	base := &r.signIn(session, ownTopic).SessionListBase
	r.changeRecord(session, func(record *stores.Session) { record.Unfinished = []string{"ses_b"} })
	require.Empty(t, r.replaced(session).Sessions)
	for range 2 {
		got := r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: base, Replaces: []string{"ses_c"}}).List
		require.Equal(t, []string{"ses_b", "ses_c"}, r.record(session).Unfinished)
		base = &got.SessionListBase
		require.Zero(t, got.LeftOut)
		names := r.replaced(session).Sessions
		require.Len(t, names, 2, "a handover gives away the names of this value alone")
		require.Equal(t, "ses_c", names[0].Session)
		require.Equal(t, "ses_b", names[1].Session)
	}
}

func TestNamesOfTwoCallsStandTogether(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	base := &r.signIn(session, ownTopic).SessionListBase
	key := recordsBucket + "replaced." + session
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[1], key)
	release := make(chan struct{})
	relay.HoldNext(release)
	held := r.startReplica(relay.URL())
	answered := make(chan error, 1)
	go func() {
		_, err := held.try(session, native.SessionListRequest{Base: base, Replaces: []string{"ses_c"}})
		answered <- err
	}()
	testnats.AwaitSent(t, relay, 1, "the name", answered)
	r.put(key, []byte(`{"v":1,"sessions":[{"session":"ses_b","since":1}],"left_out":0}`))
	close(release)
	require.NoError(t, testwait.Receive(t, "the answer to the list", answered))
	names := r.replaced(session).Sessions
	require.Len(t, names, 2)
	require.Equal(t, "ses_c", names[0].Session)
	require.Equal(t, "ses_b", names[1].Session)
	require.EqualValues(t, 1, names[1].Since)
	require.Equal(t, []string{"ses_c"}, r.record(session).Unfinished)
}

func TestASignInThatWaitedBehindOthersComesBackSooner(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	base := &r.signIn(session, ownTopic).SessionListBase
	places := r.calls.settings.Places
	for range stores.ReadShares()[stores.List] {
		held, err := places.Take(r.context(), stores.List)
		require.NoError(t, err)
		defer held.Release()
	}
	wait := func(request native.SessionListRequest) (time.Duration, *lists.TryAgain) {
		again := r.refuses(session, request)
		after, full := Wait(again)
		require.False(t, full)
		return after, again
	}
	after, again := wait(native.SessionListRequest{Base: base})
	require.False(t, again.Crowded)
	require.GreaterOrEqual(t, after, RetryMin)

	armed := r.clock.Arms()
	refused := make(chan *lists.TryAgain, 1)
	go func() {
		_, err := r.try(session, startOn(base))
		var again *lists.TryAgain
		_ = errors.As(err, &again)
		refused <- again
	}()
	testwait.Eventually(t, "the sign-in waits for its place", func() bool { return r.clock.Arms() > armed })
	r.advance(lists.SignInWait)
	again = testwait.Receive(t, "the crowded sign-in's answer", refused)
	require.NotNil(t, again)
	require.True(t, again.Crowded)
	after, _ = Wait(again)
	require.LessOrEqual(t, after, SignInRetryMax)
}

func TestAListWithOtherRightsSaysWhatItLacked(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	wide := fullScope
	wide.Projects = []string{"ALPHA", "BETA"}
	ask := func(scope native.CanonicalScope, status string, request native.SessionListRequest) native.SessionListResult {
		t.Helper()
		got, err := r.calls.List(r.context(), r.conn, callerOf(t, session, scope), request, noPresence)
		require.NoError(t, err)
		require.Equal(t, status, got.Status)
		return got
	}
	none := ask(wide, native.SessionListStatusNoList, startOn(nil))
	first := ask(wide, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic)).List
	narrow := ask(fullScope, native.SessionListStatusStored, startOn(&first.SessionListBase)).List
	require.Equal(t, callerOf(t, session, fullScope).ContextID, r.record(session).ContextID)

	lacking := &native.SessionListLacks{Projects: []string{"BETA"}}
	overtaken := ask(wide, native.SessionListStatusChanged, native.SessionListRequest{Base: &first.SessionListBase})
	require.Equal(t, narrow, overtaken.List)
	require.Equal(t, callerOf(t, session, fullScope).ContextID, overtaken.ContextID)
	require.Equal(t, lacking, overtaken.Lacks)

	back := ask(wide, native.SessionListStatusStored, startOn(&narrow.SessionListBase)).List
	late := ask(wide, native.SessionListStatusChanged, native.SessionListRequest{Base: &first.SessionListBase})
	require.Equal(t, back, late.List)
	require.Equal(t, lacking, late.Lacks, "a list between the two lacked the project")
	require.Nil(t, ask(fullScope, native.SessionListStatusChanged, native.SessionListRequest{Base: &first.SessionListBase}).Lacks)

	ask(wide, native.SessionListStatusEnded, ending(back))
	require.Equal(t, lacking, ask(wide, native.SessionListStatusNoList, startOn(&first.SessionListBase)).Lacks)
}

func TestARequestThatIsTooLargeChangesNothing(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	base := &r.signIn(session, ownTopic).SessionListBase
	wide := wideTopics(400)
	for _, request := range []native.SessionListRequest{{Add: wide}, {Remove: wide}, {Saved: wide}} {
		request.Base = base
		_, err := r.try(session, request)
		var tooLarge *Refused
		require.ErrorAs(t, err, &tooLarge)
		require.Equal(t, native.SessionCallRefusalListTooLarge, tooLarge.Code)
	}
	require.Equal(t, *base, r.ask(session, native.SessionListStatusChanged, startOn(nil)).List.SessionListBase)
}

func TestANewSessionIsBelievedOnlyWhereTheServiceKnowsNothing(t *testing.T) {
	r := startRig(t)
	const fresh, read, before = "ses_a", "ses_b", "ses_c"
	r.changeRecord(read, func(record *stores.Session) { record.Place = stores.CopyPosition{Seq: 3, LogSeq: 1} })
	r.changeRecord(before, func(record *stores.Session) { record.MailboxID = "mail-before." + lossValue })
	for _, session := range []string{fresh, read, before} {
		none := r.ask(session, native.SessionListStatusNoList, startOn(nil))
		whole := wholeAfter(none, nil, ownTopic)
		whole.NewSession = true
		r.ask(session, native.SessionListStatusStored, whole)
		if session == fresh {
			require.Empty(t, r.gaps(session))
		} else {
			require.Len(t, r.gaps(session), 1, session)
		}
	}
}

func TestAListWaitsForEachSliceAndAHeartbeatDoesNot(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	list := r.signIn(session, ownTopic)
	other := (topology.FanoutSliceOf(session) + 1) % native.FanoutSlices
	key, err := native.FanoutPlaceKey(other)
	const logBefore = "log-before." + lossValue
	r.putFanout(key, err, native.FanoutPlace{LogID: logBefore, LogSeq: 1, LogAt: 1, Began: &native.FanoutBegan{LogID: logBefore}, MailboxID: mailIdentity}.Encode)
	restarted := r.startReplica(r.cluster.URL())
	restarted.refuses(session, native.SessionListRequest{Base: &list.SessionListBase, Add: []string{otherTopic}})
	restarted.refuses(session, ending(list))
	require.Equal(t, list.ListSeq, *restarted.stands(session).ListSeq)
	r.putPlace(other, 0)
	restarted.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Add: []string{otherTopic}})
}

func TestAListFindsRoomForItsLossInAFullRecord(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	list := r.signIn(session, ownTopic)
	full := make([]stores.StoredGap, 32)
	for i := range full {
		full[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindLost, Session: session, MailboxID: fmt.Sprintf("mail-%d", i), Since: 1, Noted: true}
	}
	gaps, err := stores.EncodeGaps(full)
	require.NoError(t, err)
	r.changeRecord(session, func(record *stores.Session) { record.Gaps = gaps })
	lost := native.SessionListBase{LogID: list.LogID, ListSeq: list.ListSeq, Write: ownWrite}
	for range 2 {
		changed := r.ask(session, native.SessionListStatusChanged, native.SessionListRequest{Base: &lost, Add: []string{otherTopic}})
		held := r.gaps(session)
		require.Len(t, held, 33)
		require.NotNil(t, changed.Gap)
		require.Equal(t, held[32].ID, changed.Gap.GapID)
		require.Equal(t, mailIdentity, changed.Gap.MailboxID)
	}
	seq, _ := r.entry(session)
	require.Equal(t, list.ListSeq, seq)
}

func TestAReplacedSessionCannotChangeItsList(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	seq := r.plant(session, r.handover(session, "ses_b", 0))
	base := &r.ask(session, native.SessionListStatusChanged, startOn(nil)).List.SessionListBase
	r.refuses(session, native.SessionListRequest{Base: base, Add: []string{otherTopic}})
	written := false
	_, err := r.calls.List(r.context(), r.conn, callerOf(t, session, fullScope), startOn(base), func(context.Context) error {
		written = true
		return nil
	})
	var again *lists.TryAgain
	require.ErrorAs(t, err, &again)
	require.False(t, written)
	last, _ := r.entry(session)
	require.Equal(t, seq, last, "the mail stays with the session that has it")
}
