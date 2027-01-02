//go:build natslive

package calls

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func lossOf(t *testing.T, project string, before time.Duration, openStart bool) native.TransferLoss {
	t.Helper()
	facts, err := json.Marshal(session.ExpiryAccessFacts{OriginFamily: "dispatch", Projects: []string{project}, Asks: &session.ExpiryAsks{}})
	require.NoError(t, err)
	return native.TransferLoss{Since: moveBegan.Add(-before), OpenStart: openStart, AccessFacts: facts}
}

func (s *stocked) moveThatLost(change uint64, lost ...native.TransferLoss) native.Transfer {
	s.t.Helper()
	move := sinceTheDraw(movedHere(change, s.lastNumber()))
	move.Change.Start.Lost = lost
	return move
}

func (s *stocked) tellsLoss(reader, of string, since time.Time, openStart bool) native.SessionMailPage {
	s.t.Helper()
	page := s.mail(reader, nil)
	require.Len(s.t, page.Gaps, 1)
	gap := page.Gaps[0]
	require.Equal(s.t, native.SessionMailGapKindLost, gap.Kind)
	require.Equal(s.t, of, gap.Session)
	require.Equal(s.t, uint64(since.UnixMilli()), gap.Since)
	require.Equal(s.t, openStart, gap.OpenStart)
	require.Zero(s.t, s.record(of).MoveLost)
	require.Equal(s.t, toldIn(page), toldIn(s.mail(reader, nil)), "the next page has the same gap")
	return page
}

func (s *stocked) tellsNoLoss(reader, of string, waits uint64) {
	s.t.Helper()
	require.Empty(s.t, s.mail(reader, nil).Gaps)
	require.Equal(s.t, waits, s.record(of).MoveLost)
	require.Empty(s.t, s.gaps(of))
}

func TestTheLossesOfAMoveAreOneGap(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	s.listsPrivate("SECRET")
	s.firstListAfter(mover, s.moveThatLost(7,
		lossOf(t, "ALPHA", time.Hour, false), lossOf(t, "SECRET", 3*time.Hour, true), lossOf(t, "ALPHA", 2*time.Hour, false)))
	s.tellsLoss(mover, mover, moveBegan.Add(-2*time.Hour), false)
}

func TestALossWithoutFactsIsToldToEachSession(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	s.firstListAfter(mover, s.moveThatLost(7, native.TransferLoss{Since: moveBegan, OpenStart: true}))
	s.tellsLoss(mover, mover, moveBegan, true)
}

func TestALossFromTheStartOf1970LeavesThePageValid(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	s.firstListAfter(mover, s.moveThatLost(7, native.TransferLoss{Since: time.UnixMilli(0).UTC()}))
	page := s.mail(mover, nil)
	_, err := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: gapID, Result: &page})
	require.NoError(t, err)
	s.tellsLoss(mover, mover, time.UnixMilli(1), false)
}

func TestALossThatTheSessionMayNotKnowIsNotTold(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	s.listsPrivate("SECRET")
	s.firstListAfter(mover, s.moveThatLost(7, lossOf(t, "SECRET", time.Hour, true)))
	s.tellsNoLoss(mover, mover, 0)
}

func TestTheLossesOfAMoveWaitUntilEachCanBeJudged(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	s.listsPrivate()
	known := lossOf(t, "ALPHA", time.Hour, false)
	later := native.TransferLoss{Since: moveBegan, AccessFacts: json.RawMessage(`{"a_later_fact":true}`)}
	s.firstListAfter(mover, s.moveThatLost(7, known, later))
	s.tellsNoLoss(mover, mover, 7)
	s.spoilsTheMove(mover)
	s.tellsNoLoss(mover, mover, 7)
	s.moved(mover, s.moveThatLost(7, known))
	s.unfinishesList()
	s.tellsNoLoss(mover, mover, 7)
	s.listsPrivate()
	require.Len(t, s.hearsAtABeat(mover).Gaps, 1, "no other mail has come")
	s.tellsLoss(mover, mover, known.Since, false)
}

func TestTheLossesOfAnotherMoveAreNotTold(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	lost := native.TransferLoss{Since: moveBegan}
	s.firstListAfter(mover, s.moveThatLost(7, lost))
	s.moved(mover, s.moveThatLost(9, lost))
	s.tellsNoLoss(mover, mover, 0)
}

func TestALossWhoseMoveHasNoRecordIsToldFromTheOldestMail(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	oldest := func() uint64 { return uint64(testwait.Now().Add(-72 * time.Hour).UnixMilli()) }
	s.signIn(mover, ownTopic)
	s.changeRecord(mover, func(record *stores.Session) { record.MoveLost = 7 })
	asked := oldest()
	gaps := s.mail(mover, nil).Gaps
	require.Len(t, gaps, 1)
	require.Equal(t, native.SessionMailGapKindLost, gaps[0].Kind)
	require.True(t, gaps[0].OpenStart)
	require.GreaterOrEqual(t, gaps[0].Since, asked)
	require.LessOrEqual(t, gaps[0].Since, oldest())
	require.Zero(t, s.record(mover).MoveLost)
}

func TestAMailboxWhoseMoveIsNotJudgedIsNotFinished(t *testing.T) {
	s := stock(startRig(t))
	const reader, replaced = "ses_a", "ses_b"
	s.signIn(reader, ownTopic)
	s.replaces(reader, replaced)
	s.changeRecord(replaced, func(record *stores.Session) { record.MoveLost = 7 })
	s.spoilsTheMove(replaced)
	s.tellsNoLoss(reader, replaced, 7)
	s.stands(reader)
	s.advance(time.Minute)
	s.stands(reader)
	s.namesStand(reader, nil, replaced)
	s.moved(replaced, s.moveThatLost(7, native.TransferLoss{Since: moveBegan}))
	require.Len(t, s.hearsAtABeat(reader).Gaps, 1, "no other mail has come")
	s.saves(reader, s.tellsLoss(reader, replaced, moveBegan, false))
	s.leavesAfterTwoLooks(reader)
}

func TestALossIsToldBesideMailboxesThatGiveNoAnswer(t *testing.T) {
	s := stock(startRig(t))
	const reader, replaced = "ses_a", "ses_b"
	s.signIn(reader, ownTopic)
	silent := []string{"ses_c", "ses_d"}
	s.replaces(reader, append([]string{replaced}, silent...)...)
	for _, session := range silent {
		s.holds(session, nil)
	}
	s.changeRecord(replaced, func(record *stores.Session) { record.MoveLost = 7 })
	s.moved(replaced, s.moveThatLost(7, native.TransferLoss{Since: moveBegan}))
	ctx, cancel := context.WithTimeout(s.context(), 4500*time.Millisecond)
	defer cancel()
	page, err := s.mailOf(ctx, s.losing(valueRead+native.MailboxStream), reader, nil)
	require.NoError(t, err)
	require.Empty(t, page.Copies)
	require.Len(t, page.Gaps, 1)
	require.Equal(t, replaced, page.Gaps[0].Session)
}

func TestAMoveWithItsOwnGapTellsNoSecondOne(t *testing.T) {
	s := stock(startRig(t))
	const mover = "ses_a"
	s.firstListAfter(mover, atUnknownPlace(s.moveThatLost(7, native.TransferLoss{Since: moveBegan})))
	told := s.gapIDs(mover)
	require.Len(t, told, 1)
	require.Zero(t, s.record(mover).MoveLost)
	require.Equal(t, told, toldIn(s.mail(mover, nil)))
}
