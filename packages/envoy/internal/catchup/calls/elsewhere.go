package calls

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ErrElsewhere is what Mail returns beside a page without a copy since another replica reads the old copies that it
// needs. The page is right as it stands. A loss or a copy given again stands on each page until the session confirms it,
// so neither of them keeps old mail back. A page of a full record is not handed on, since nothing can be added to it.
var ErrElsewhere = errors.New("calls: the page needs old mail that another replica reads")

// Gives says whether a page has mail or a loss for its session.
func Gives(page native.SessionMailPage) bool {
	return len(page.Copies)+len(page.Gaps)+len(page.GivenAgain) != 0
}

func (m *mailCall) needsAnother(page native.SessionMailPage) bool {
	switch {
	case !m.elsewhere.Load():
		return false
	case len(page.Copies) == 0 && !page.GapsFull:
		return m.asksLate || m.againElsewhere.Load() || page.RetryAfterMs != 0
	case m.asksLate:
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.asked, m.caller.Session)
	}
	return false
}
