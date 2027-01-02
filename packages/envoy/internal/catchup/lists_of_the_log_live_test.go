//go:build natslive

package catchup_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// TestFanoutStartsFromTheListsThatTheLogAloneHolds loses all three stores where a list was written again, and where
// nobody states again which session another one replaced.
func TestFanoutStartsFromTheListsThatTheLogAloneHolds(t *testing.T) {
	const again, replaced, heir = "ses_whole", "ses_old", "ses_new"
	h := startFullHub(t, again, replaced, heir)
	h.follows(again, replaced)
	h.sends(again, replaced)
	first := h.lastEntry(again)
	list := first.List
	list.ListID, list.FirstSeq, list.FirstWrite = newRequestID(), &first.seq, first.Write
	h.plants(again, list)
	h.sends(again)
	h.leaves(replaced)
	h.follows(heir)
	h.takesOver(heir, replaced)
	h.sent[heir] = []uint64{h.logs(directTo(replaced)), h.logs(directTo(replaced))}
	h.passesAll()
	waits := h.hears(heir).copies
	require.Equal(t, h.sent[heir], logNumbers(waits[heir]))
	h.handles(heir, map[string]native.SessionMailCopy{replaced: waits[replaced][len(waits[replaced])-1], heir: waits[heir][0]})
	require.Equal(t, uint64(1), first.seq)
	h.losesAllThree("", runsAs{duties: true})
	h.passesAll()

	h.play("mail from before the list was written again comes too", func(t *testing.T) {
		h.comesBack(again)
		got := h.hears(again)
		require.Equal(t, h.sent[again], logNumbers(got.copies[again]))
		require.NotEmpty(t, h.fanoutGaps(again))
		got.requireOneNoticeOfTheService(t, again)
		require.Empty(t, got.untold)
	})

	h.play("direct mail to a replaced name reaches its successor, who names nobody", func(t *testing.T) {
		h.comesBack(heir)
		got := h.hears(heir)
		require.Equal(t, h.sent[heir], logNumbers(got.copies[heir]))
		got.requireOneNoticeOfTheService(t, heir)
		require.Empty(t, got.untold)
	})

	h.play("fan-out tells each session that gets its own mail once that it stood still", func(t *testing.T) {
		stoodStill := func(session string) (told []native.FanoutGap) {
			for _, gap := range h.fanoutGaps(session) {
				if gap.Reason == native.FanoutGapStoodStill {
					told = append(told, gap)
				}
			}
			return told
		}
		for _, session := range []string{again, heir} {
			told := stoodStill(session)
			require.Len(t, told, 1, session)
			require.WithinDuration(t, time.Now().Add(-look.NoPlaceTells), time.UnixMilli(int64(told[0].Since)), 15*time.Minute, session)
		}
		require.Empty(t, stoodStill(replaced), "%s gets the mail of %s", heir, replaced)
	})
}

func (h *mailHub) fanoutGaps(session string) (gaps []native.FanoutGap) {
	h.t.Helper()
	context, err := native.ContextID(session, fullScope.Authority())
	require.NoError(h.t, err)
	mailbox, err := native.SessionMailboxSubject(session, context)
	require.NoError(h.t, err)
	messages, err := testnats.StoredMessages(h.stored, native.MailboxStream)
	require.NoError(h.t, err)
	for _, message := range messages {
		header, err := native.ParseCopyHeader(message.Header)
		require.NoError(h.t, err)
		if message.Subject != mailbox || header.Kind != native.SessionLiveGap {
			continue
		}
		gap, err := native.DecodeFanoutGap(message.Data)
		require.NoError(h.t, err)
		gaps = append(gaps, gap)
	}
	return gaps
}
