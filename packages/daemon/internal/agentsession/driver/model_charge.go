package driver

import (
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func (s *session) chargeStoppedAttempt(call core.CallModel, out modelcall.Outcome) error {
	if len(out.Attempts) != 0 {
		a := out.Attempts[len(out.Attempts)-1]
		usage := modelcall.Usage(a.Result.AttemptUsage())
		if a.ID != "" && usage != (event.Usage{}) {
			err := s.write(event.KindModelCharge, event.ModelCharge{
				Turn: int(call.Turn), Step: int(call.Step), AttemptID: a.ID, Usage: usage,
			})
			if errors.Is(err, sessionlog.ErrAttemptConflict) {
				return s.readAttemptWinner(call, out)
			}
			return err
		}
	}
	return s.catchUp()
}

func (s *session) readAttemptWinner(call core.CallModel, out modelcall.Outcome) error {
	if len(out.Attempts) == 0 || out.Attempts[len(out.Attempts)-1].ID == "" {
		return errors.New("model attempt conflict without an attempt identity")
	}
	id := out.Attempts[len(out.Attempts)-1].ID
	if _, err := s.log().ModelAttempt(s.ctx(), s.id, int(call.Turn), id); err != nil {
		return fmt.Errorf("read model attempt %s: %w", id, err)
	}
	return s.catchUp()
}
