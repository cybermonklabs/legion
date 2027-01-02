package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/consumernames"
)

// SessionReadFloorAsItStands is SessionReadFloor for a program that may change no consumer and no record of one, such as
// the mover of a group of roles. The session's own record says which consumer it has, whatever the listeners' setting of
// the names (consumernames.ModeEnvVar), and a session without a record has the one with the fixed name. c must keep the
// fixed names, which it does unless WithConsumerNames says otherwise.
func (c *Client) SessionReadFloorAsItStands(ctx context.Context, sessionID string) (uint64, bool, error) {
	if consumernames.CheckKey(sessionID) == nil {
		record, _, err := c.SelectionStore().Read(ctx, sessionID)
		switch {
		case errors.Is(err, consumernames.ErrNoStore), errors.Is(err, consumernames.ErrNoRecord), errors.Is(err, consumernames.ErrRecordDeleted):
		case err != nil:
			return 0, false, fmt.Errorf("bus: read which consumer session %q has: %w", sessionID, err)
		case record.Current != "":
			info, err := c.sessionReader().InfoByName(ctx, record.Current)
			if err == nil {
				return ackFloor(info), true, nil
			}
			if !errors.Is(err, ErrSessionConsumerNotFound) {
				return 0, false, err
			}
		}
	}
	floor, known, err := c.SessionReadFloor(ctx, sessionID)
	if errors.Is(err, ErrNoSessionConsumerName) {
		return 0, false, nil
	}
	return floor, known, err
}
