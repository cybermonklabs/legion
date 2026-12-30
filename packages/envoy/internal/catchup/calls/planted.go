package calls

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// PlantedMove is the newest move of a session between its two paths. Without Unread it has ended, and Away says that it
// led to the old path.
type PlantedMove struct {
	Change     uint64
	Away       bool
	Start      mailrules.LogPosition
	StartKnown bool
	Topics     []string
	Unread     bool
}

// PlantMovesForTest has c go by what planted says of a session, and by the stored record where it says nothing: no
// stored form can name the end of a move yet. t keeps it out of a service's own code.
func (c *Calls) PlantMovesForTest(t testing.TB, planted func(session string) (PlantedMove, bool)) {
	t.Helper()
	read := c.moves
	c.moves = func(ctx context.Context, store *stores.Store, session string) moveRecord {
		move, is := planted(session)
		switch {
		case !is:
			return read(ctx, store, session)
		case move.Unread:
			return moveRecord{state: moveUnread, err: errors.New("the record of the move has no answer")}
		}
		return moveRecord{state: moveClosed, onNewPath: !move.Away, change: move.Change, start: move.Start, startKnown: move.StartKnown, topics: move.Topics}
	}
}
