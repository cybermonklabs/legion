package calls

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestAPageIsHandedOnUnlessItHasACopy(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	copied := []native.SessionMailCopy{{Session: session, Seq: 7}}
	gaps := []native.SessionMailPageGap{{GapID: gapID, Session: session, LastLost: 5}}
	again := []native.SessionGivenCopy{{GivenAt: 1, SessionMailCopy: native.SessionMailCopy{Session: session, Seq: 3}}}
	for _, row := range []struct {
		name          string
		page          native.SessionMailPage
		here          bool
		late, given   bool
		another, asks bool
	}{
		{name: "a_page_that_waits", page: native.SessionMailPage{RetryAfterMs: 8000}, another: true},
		{name: "a_loss_that_is_not_confirmed", page: native.SessionMailPage{RetryAfterMs: 8000, Gaps: gaps}, another: true},
		{name: "a_copy_given_again", page: native.SessionMailPage{RetryAfterMs: 8000, GivenAgain: again}, another: true},
		{name: "a_copy", page: native.SessionMailPage{RetryAfterMs: 8000, Copies: copied}},
		{name: "a_copy_beside_a_loss", page: native.SessionMailPage{RetryAfterMs: 8000, Copies: copied, Gaps: gaps}},
		{name: "a_full_record", page: native.SessionMailPage{RetryAfterMs: 8000, Gaps: gaps, GapsFull: true}},
		{name: "a_page_that_waits_for_nothing", page: native.SessionMailPage{}},
		{name: "a_page_whose_old_mail_is_read_here", page: native.SessionMailPage{RetryAfterMs: 8000}, here: true},
		{name: "a_late_question", page: native.SessionMailPage{}, late: true, another: true, asks: true},
		{name: "a_late_question_beside_a_loss", page: native.SessionMailPage{Gaps: gaps}, late: true, another: true, asks: true},
		{name: "a_late_question_beside_a_copy", page: native.SessionMailPage{Copies: copied}, late: true},
		{name: "a_late_question_of_a_full_record", page: native.SessionMailPage{RetryAfterMs: 8000, Gaps: gaps, GapsFull: true}, late: true},
		{name: "a_copy_to_give_again_that_is_read_elsewhere", page: native.SessionMailPage{}, given: true, another: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := &mailCall{Calls: &Calls{asked: map[string]time.Time{}}, caller: Caller{Session: session}, asksLate: row.late}
			if row.late {
				m.asked[session] = time.Unix(1, 0)
			}
			m.elsewhere.Store(!row.here)
			m.againElsewhere.Store(row.given)
			require.Equal(t, row.another, m.needsAnother(row.page))
			require.Equal(t, row.asks, len(m.asked) != 0, "the minute's question is used up")
		})
	}
}
