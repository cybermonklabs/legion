package catchup

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	waitForOld = calls.RetryMin
	waitForRow = calls.RetryMin - time.Millisecond
	noWait     = time.Duration(0)
)

func endsAt(seq uint64, wait time.Duration) native.SessionMailPage {
	return native.SessionMailPage{Through: map[string]native.SessionPlace{watched: {Seq: seq}}, RetryAfterMs: uint64(wait.Milliseconds())}
}

func TestASessionIsNamedWhileItsMailStandsStill(t *testing.T) {
	t.Parallel()
	withReplaced := func(seq uint64) native.SessionMailPage {
		page := endsAt(4, waitForOld)
		page.Through["ses_replaced"] = native.SessionPlace{Seq: seq}
		return page
	}
	gapsFull := endsAt(4, waitForOld)
	gapsFull.GapsFull = true
	type answer struct {
		after time.Duration
		page  native.SessionMailPage
		named time.Duration
	}
	for name, answers := range map[string][]answer{
		"at_one_place": {
			{0, endsAt(4, waitForOld), 0},
			{2 * time.Minute, endsAt(4, waitForOld), 0},
			{time.Second, endsAt(4, waitForOld), 2*time.Minute + time.Second},
			{4 * time.Minute, endsAt(4, waitForOld), 0},
			{4 * time.Minute, endsAt(4, waitForOld), 0},
			{2*time.Minute - time.Second, endsAt(4, waitForOld), 0},
			{time.Second, endsAt(4, waitForOld), 12*time.Minute + time.Second},
		},
		"that_moves_on": {
			{0, endsAt(4, waitForOld), 0},
			{90 * time.Second, endsAt(5, waitForOld), 0},
			{90 * time.Second, endsAt(5, waitForOld), 0},
		},
		"of_a_replaced_session_moves_on": {
			{0, withReplaced(7), 0},
			{90 * time.Second, withReplaced(8), 0},
			{90 * time.Second, withReplaced(9), 0},
		},
		"with_a_whole_page_between": {
			{0, endsAt(4, waitForOld), 0},
			{time.Minute, endsAt(4, noWait), 0},
			{90 * time.Second, endsAt(4, waitForOld), 0},
		},
		"with_a_page_of_gaps_between": {
			{0, endsAt(4, waitForOld), 0},
			{time.Minute, gapsFull, 0},
			{90 * time.Second, endsAt(4, waitForOld), 0},
		},
		"with_a_wait_for_the_row_between": {
			{0, endsAt(4, waitForRow), 0},
			{time.Minute, endsAt(4, waitForOld), 0},
			{2*time.Minute + time.Second, endsAt(4, waitForRow), 0},
			{time.Second, endsAt(4, waitForOld), 2*time.Minute + 2*time.Second},
		},
		"with_a_wait_for_the_row_at_a_higher_place_between": {
			{0, endsAt(4, waitForOld), 0},
			{time.Minute, endsAt(5, waitForRow), 0},
			{90 * time.Second, endsAt(4, waitForOld), 0},
		},
		"with_five_silent_minutes_between": {
			{0, endsAt(4, waitForOld), 0},
			{5 * time.Minute, endsAt(4, waitForOld), 0},
		},
		"twice_within_ten_minutes": {
			{0, endsAt(4, waitForOld), 0},
			{3 * time.Minute, endsAt(4, waitForOld), 3 * time.Minute},
			{time.Second, endsAt(4, noWait), 0},
			{time.Second, endsAt(4, waitForOld), 0},
			{3 * time.Minute, endsAt(4, waitForOld), 0},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, now := newStanding(), time.Unix(1_800_000_000, 0)
			for i, each := range answers {
				now = now.Add(each.after)
				require.Equal(t, each.named, s.answered(watched, each.page, now), "answer %d", i)
			}
		})
	}
}

func TestNothingStaysOfASessionThatIsNoLongerHeard(t *testing.T) {
	t.Parallel()
	const other = "ses_other"
	s, now := newStanding(), time.Unix(1_800_000_000, 0)
	s.answered(watched, endsAt(4, waitForOld), now)
	now = now.Add(3 * time.Minute)
	require.NotZero(t, s.answered(watched, endsAt(4, waitForOld), now))

	now = now.Add(unheardFor)
	s.answered(other, endsAt(4, waitForOld), now)
	require.NotContains(t, s.sessions, watched)
	require.Contains(t, s.said, watched, "it may not be named again yet")
	now = now.Add(sayStandingEvery - unheardFor)
	s.answered(other, endsAt(4, noWait), now)
	require.Empty(t, s.sessions)
	require.Empty(t, s.said)
}
