package calls

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	firstWrite = "11111111111111111111111111111111"
	ownWrite   = "22222222222222222222222222222222"
	gapID      = "33333333333333333333333333333333"
)

var rightsHash = strings.Repeat("c", 64)

var fullScope = native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{"ALPHA"}, Owner: "legion", OnBehalfOf: "somebody", BindingGeneration: 1}

func textOf(t *testing.T, scope native.CanonicalScope) json.RawMessage {
	t.Helper()
	text, err := native.EncodeTokenAnswer(scope)
	require.NoError(t, err)
	return text
}

func renewedList(t *testing.T, change func(*listentry.List)) lists.State {
	t.Helper()
	list := listentry.List{
		ContextID: rightsHash, Scope: textOf(t, fullScope), ListID: "list-a", Topics: []string{"notifications.dispatch.ALPHA.>", "notifications.dispatch.>"},
		TakenOff: map[string][]string{"private_project": {"notifications.dispatch.BETA.>"}}, FirstSeq: new(uint64(40)), FirstWrite: firstWrite, SignIn: true,
	}
	if change != nil {
		change(&list)
	}
	log := stores.Identity{Name: "log-a.v1"}
	log.Info.Config.Subjects = bus.StreamCapturableSubjects()
	return lists.State{
		Session: "ses_a", Log: log, Mailboxes: stores.Identity{Name: "mail-a.v1"},
		Newest:     &mailrules.ListEntry{LogID: "log-a.v1", Number: 90, FirstNumber: 40, WriteID: ownWrite, FirstWrite: firstWrite, Kind: kindList},
		NewestList: list,
	}
}

func TestEachAnswerHasTheFieldsOfItsStatus(t *testing.T) {
	at := renewedList(t, nil)
	shown := &native.SessionList{
		SessionListBase: native.SessionListBase{LogID: "log-a.v1", ListSeq: 40, Write: firstWrite}, ListID: "list-a",
		Topics:    at.NewestList.Topics,
		LeavesOut: leavesOut(at.Session, fullScope, at.Log.Info.Config.Subjects, at.NewestList.Topics),
		TakenOff:  at.NewestList.TakenOff,
	}
	require.NotEmpty(t, shown.LeavesOut, "a topic over all of Dispatch leaves something out")
	moved := renewedList(t, func(l *listentry.List) {
		l.CameBy, l.LeftOut, l.LeftOutSince = new(uint64(7)), 3, new(int64(1700))
	})
	movedShown := *shown
	movedShown.CameBy, movedShown.LeftOut, movedShown.LeftOutSince = 7, 3, 1700
	gap := &mailrules.Gap{ID: gapID, Kind: native.SessionMailGapKindLost, Session: "ses_a", MailboxID: "mail-a.v1", Since: 1600, OpenStart: true}
	shownGap := &native.SessionMailPageGap{GapID: gapID, Kind: native.SessionMailGapKindLost, Session: "ses_a", MailboxID: "mail-a.v1", Since: 1600, OpenStart: true}
	lacks := &mailrules.MissingRights{Projects: []string{"BETA"}, Others: true}
	shownLacks := &native.SessionListLacks{Projects: []string{"BETA"}, Others: true}

	for _, row := range []struct {
		name     string
		decision mailrules.ListDecision
		at       lists.State
		beside   told
		want     native.SessionListResult
	}{
		{"no list at all", mailrules.ListDecision{Status: "no_list"}, lists.State{}, told{}, native.SessionListResult{Status: "no_list"}},
		{
			"no list, over an own end", mailrules.ListDecision{Status: "no_list", LastWrite: firstWrite, CameBy: 7, Lacks: lacks}, at, told{},
			native.SessionListResult{Status: "no_list", LastWrite: firstWrite, CameBy: 7, Lacks: shownLacks},
		},
		{
			"another list", mailrules.ListDecision{Status: "changed", ContextID: rightsHash, Lacks: lacks, Gap: gap}, at, told{Scope: fullScope},
			native.SessionListResult{Status: "changed", List: shown, ContextID: rightsHash, Lacks: shownLacks, Gap: shownGap},
		},
		{
			"another list that lacks nothing", mailrules.ListDecision{Status: "changed", ContextID: rightsHash}, moved, told{Scope: fullScope},
			native.SessionListResult{Status: "changed", List: &movedShown, ContextID: rightsHash},
		},
		{
			"stored", mailrules.ListDecision{Status: "stored"}, at, told{Scope: fullScope},
			native.SessionListResult{Status: "stored", List: shown},
		},
		{
			"stored, with all that can stand beside it",
			mailrules.ListDecision{
				Status: "stored", Gap: gap, Added: []string{"notifications.dispatch.>"},
				Refused: []mailrules.TopicRefusal{{Topic: "a b", Reason: "not_a_topic"}, {Topic: "x", Reason: "raw_ci", Instead: "y"}},
			},
			moved, told{Scope: fullScope, Saved: "7.log-a.v1"},
			native.SessionListResult{
				Status: "stored", List: &movedShown, Gap: shownGap, Added: []string{"notifications.dispatch.>"}, PathChangeSaved: "7.log-a.v1",
				Refused: []native.SessionTopicRefusal{{Topic: "a b", Reason: "not_a_topic"}, {Topic: "x", Reason: "raw_ci", Instead: "y"}},
			},
		},
		{"ended", mailrules.ListDecision{Status: "ended"}, at, told{}, native.SessionListResult{Status: "ended"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := resultOf(row.decision, row.at, row.beside)
			require.Equal(t, row.want, got)
			sent, err := native.EncodeSessionListAnswer(native.SessionCallAnswer[native.SessionListResult]{RequestID: gapID, Result: &got})
			require.NoError(t, err)
			read, err := native.DecodeSessionListAnswer(sent)
			require.NoError(t, err)
			require.Equal(t, row.want.Status, read.Result.Status)
		})
	}
}

func TestAnAnswerNamesAsNotStoredWhatItsLogDoesNotStore(t *testing.T) {
	t.Parallel()
	const ofALaterBuild, ofThisBuild = "notifications.later.>", "notifications.whatsapp.>"
	at := renewedList(t, func(l *listentry.List) { l.Topics = []string{ofALaterBuild, ofThisBuild} })
	at.Log.Info.Config.Subjects = []string{ofALaterBuild}
	scope := fullScope
	scope.Member = native.TokenMemberFull
	require.Equal(t, []native.SessionTopicGap{
		{Topic: ofALaterBuild, What: []string{"private_projects"}},
		{Topic: ofThisBuild, What: []string{"not_stored"}},
	}, listOf(at, scope).LeavesOut)
}

func TestEachWaitLiesInItsRange(t *testing.T) {
	const draws = 2000
	again := func(change func(*lists.TryAgain)) error {
		err := &lists.TryAgain{Why: "now"}
		change(err)
		return fmt.Errorf("the call: %w", err)
	}
	ms := func(d time.Duration) time.Duration { return d / time.Millisecond }
	for _, row := range []struct {
		name     string
		wait     func() (time.Duration, bool)
		from, to time.Duration
		full     bool
	}{
		{"a failure of its own", func() (time.Duration, bool) { return Wait(errors.New("no answer")) }, RetryMin, RetryMax, false},
		{"nothing can be decided now", func() (time.Duration, bool) { return Wait(again(func(*lists.TryAgain) {})) }, RetryMin, RetryMax, false},
		{"no room for a gap", func() (time.Duration, bool) { return Wait(again(func(e *lists.TryAgain) { e.GapsFull = true })) }, RetryMin, RetryMax, true},
		{"a crowded sign-in", func() (time.Duration, bool) { return Wait(again(func(e *lists.TryAgain) { e.Crowded = true })) }, SignInRetryMin, SignInRetryMax, false},
		{"the list is being written", func() (time.Duration, bool) { return Wait(lists.ErrBeingWritten) }, shortRetryMin, shortRetryMax, false},
		{"somebody else finishes the list", func() (time.Duration, bool) {
			return Wait(again(func(e *lists.TryAgain) { e.Err = lists.ErrBeingWritten }))
		}, shortRetryMin, shortRetryMax, false},
		{"a store that was silent", func() (time.Duration, bool) {
			return Wait(againSoon(again(func(e *lists.TryAgain) { e.Crowded = true }), true))
		}, shortRetryMin, shortRetryMax, false},
		{"a store that was silent, and no room for a gap", func() (time.Duration, bool) {
			return Wait(againSoon(again(func(e *lists.TryAgain) { e.GapsFull = true }), true))
		}, shortRetryMin, shortRetryMax, true},
		{"another writer was first each time", func() (time.Duration, bool) {
			_, err := readAnew(func() (struct{}, error) { return struct{}{}, lists.ErrChanged })
			return Wait(soonInACrowd(t.Context(), new(stores.Store), err))
		}, shortRetryMin, shortRetryMax, false},
		{"no server led a stream", func() (time.Duration, bool) {
			return Wait(soonInACrowd(t.Context(), new(stores.Store), again(func(e *lists.TryAgain) { e.Err = bus.ErrNoLeaderAnswered })))
		}, shortRetryMin, shortRetryMax, false},
		{"what no repeat brings nearer", func() (time.Duration, bool) {
			return Wait(soonInACrowd(t.Context(), new(stores.Store), again(func(*lists.TryAgain) {})))
		}, RetryMin, RetryMax, false},
		{"another crowded call", func() (time.Duration, bool) {
			return Wait(notCrowded(again(func(e *lists.TryAgain) { e.Crowded, e.GapsFull = true, true })))
		}, RetryMin, RetryMax, true},
		{"a topic for later", func() (time.Duration, bool) {
			d := mailrules.ListDecision{Status: "stored", Later: []string{"a"}}
			return time.Duration(resultOf(d, renewedList(t, nil), told{Scope: fullScope}).Later.RetryAfterMs), false
		}, ms(RetryMin), ms(RetryMax), false},
		{"a replaced session", func() (time.Duration, bool) {
			return time.Duration(wordOf(mailrules.ReplacementDecision{Status: native.SessionReplacedStatusTryAgain}).RetryAfterMs), false
		}, ms(RetryMin), ms(RetryMax), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			third := (row.to - row.from) / 3
			var low, high bool
			for range draws {
				wait, full := row.wait()
				require.GreaterOrEqual(t, wait, row.from)
				require.LessOrEqual(t, wait, row.to)
				require.Equal(t, row.full, full)
				low, high = low || wait < row.from+third, high || wait > row.to-third
			}
			require.True(t, low && high, "the waits do not spread over their range")
		})
	}
}

func TestOnlyAnotherWriterMakesACallBeginAnew(t *testing.T) {
	require.True(t, overtaken(fmt.Errorf("%w: a store has another identity", lists.ErrChanged)))
	require.False(t, overtaken(nil))
	require.False(t, overtaken(errors.New("no answer")))
	require.False(t, overtaken(&lists.TryAgain{Why: "the list did not come to rest", Err: lists.ErrChanged}))
}

func TestOnlyTheWordForAnotherTryNamesATime(t *testing.T) {
	again := wordOf(mailrules.ReplacementDecision{Status: native.SessionReplacedStatusTryAgain})
	require.NotZero(t, again.RetryAfterMs)
	held := mailrules.ReplacementDecision{Status: native.SessionReplacedStatusHeld, By: "ses_b"}
	require.Equal(t, native.SessionReplaced{Status: native.SessionReplacedStatusHeld, By: "ses_b"}, wordOf(held))
}
