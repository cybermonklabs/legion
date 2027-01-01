package calls

import (
	"context"
	"errors"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrElsewhere is what Mail returns beside a page without a copy since another replica reads the old copies that it
// needs. The page is right as it stands. A loss or a copy given again stands on each page until the session confirms it,
// so neither of them keeps old mail back. A page of a full record is not handed on, since nothing can be added to it.
var ErrElsewhere = errors.New("calls: the page needs old mail that another replica reads")

// Gives says whether a page has mail or a loss for its session.
func Gives(page native.SessionMailPage) bool {
	return len(page.Copies)+len(page.Gaps)+len(page.GivenAgain) != 0
}

type watchedOld struct {
	chains.Old
	elsewhere *atomic.Bool
}

func (w watchedOld) sees(err error) error {
	if errors.Is(err, chains.ErrElsewhere) {
		w.elsewhere.Store(true)
	}
	return err
}

func (w watchedOld) Run(ctx context.Context, q chains.Question) (chains.OldRun, error) {
	run, err := w.Old.Run(ctx, q)
	return run, w.sees(err)
}

func (w watchedOld) Entry(ctx context.Context, mailbox stores.Identity, session string, seq uint64) (copies.Entry, chains.Found, error) {
	entry, found, err := w.Old.Entry(ctx, mailbox, session, seq)
	return entry, found, w.sees(err)
}

func (w watchedOld) Entries(ctx context.Context, mailbox stores.Identity, wanted []chains.Wanted) ([]chains.Reading, error) {
	read, err := w.Old.Entries(ctx, mailbox, wanted)
	return read, w.sees(err)
}

func (m *mailCall) needsAnother(page native.SessionMailPage) bool {
	switch {
	case !m.elsewhere.Load():
		return false
	case len(page.Copies) == 0 && !page.GapsFull:
		return m.asksLate || page.RetryAfterMs != 0
	case m.asksLate:
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.asked, m.caller.Session)
	}
	return false
}
