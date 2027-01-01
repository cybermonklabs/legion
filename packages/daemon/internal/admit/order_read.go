package admit

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// OrderReadLimit bounds the reads of Dispatch's order in one pass.
const OrderReadLimit = 4 * time.Second

type orderReadKey struct{}

type startedKey struct{}

func startedAt(ctx context.Context, now time.Time) time.Time {
	if at, ok := ctx.Value(startedKey{}).(time.Time); ok {
		return at
	}
	return now
}

type orderUnread struct {
	issue   string
	holders []string
}

func (e *orderUnread) Error() string {
	return fmt.Sprintf("the slot for %s waits for a read of Dispatch's order from after the slot came free", e.issue)
}

// UseOrderRead sets what reads Dispatch's order before a pass gives a slot by it, and how long the
// reads of one pass may take together.
func (a *Admission) UseOrderRead(limit time.Duration, read func(context.Context) error) {
	a.orderReadLimit, a.orderRead = limit, read
}

// GiveByReadOrder runs pass, which applies one pass of admission in a transaction of its own. Where
// pass is about to give a slot by an order from before this call, it writes nothing, and it runs again
// after a read of the order. A read that fails or runs past the limit leaves the slot to the order the
// daemon has.
func (a *Admission) GiveByReadOrder(ctx context.Context, pass func(context.Context) error) error {
	ctx = context.WithValue(ctx, startedKey{}, a.now())
	var unread *orderUnread
	err := pass(context.WithValue(ctx, orderReadKey{}, unread))
	if !errors.As(err, &unread) {
		return err
	}
	reads, cancel := context.WithTimeout(ctx, a.orderReadLimit)
	defer cancel()
	for errors.As(err, &unread) {
		if err := a.orderRead(reads); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			a.log.Warn("could not read Dispatch's committed order before a slot was given, so the slot goes by the order the daemon has",
				"issue", unread.issue, "error", err)
			unread.holders = nil
		}
		err = pass(context.WithValue(ctx, orderReadKey{}, unread))
	}
	return err
}

func runsAgain(ctx context.Context) bool {
	read, _ := ctx.Value(orderReadKey{}).(*orderUnread)
	return read != nil
}

func (a *Admission) orderFollowsSlot(ctx context.Context, issue string, slots []record.Slot) (bool, error) {
	if a.orderRead == nil {
		return true, nil
	}
	read, mayRead := ctx.Value(orderReadKey{}).(*orderUnread)
	if !mayRead {
		return false, nil
	}
	holders := make([]string, 0, len(slots))
	for _, slot := range slots {
		holders = append(holders, slot.Issue)
	}
	if read == nil || slices.ContainsFunc(read.holders, func(holder string) bool { return !slices.Contains(holders, holder) }) {
		return false, &orderUnread{issue: issue, holders: holders}
	}
	return true, nil
}
