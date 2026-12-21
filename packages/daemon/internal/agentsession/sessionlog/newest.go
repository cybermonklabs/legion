package sessionlog

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func (l *PG) Newest(ctx context.Context, sid uuid.UUID, kind event.Kind, atOrBefore int64) (event.Event, bool, error) {
	var events []event.Event
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var err error
		events, _, err = queryEvents(ctx, tx, `kind = $2 and seq <= $3 order by seq desc limit 1`, sid, kind, atOrBefore)
		return err
	})
	if err != nil {
		return event.Event{}, false, fmt.Errorf("sessionlog: newest %s of %s through seq %d: %w", kind, sid, atOrBefore, err)
	}
	if len(events) == 0 {
		return event.Event{}, false, nil
	}
	return events[0], true, nil
}
