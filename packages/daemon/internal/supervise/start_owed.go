package supervise

import (
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var ErrStartOwed = errors.New("the claim's machine took the start and has not confirmed it")

// StartOwed answers a start the machine took but has not confirmed for that generation, whether or not
// its try is written. The outbox keeps the row owed and delivers it again; a second delivery of the same
// row and generation starts nothing twice. It is never a rejection.
type StartOwed struct {
	Claim      claim.Token
	Generation uint64
	Reason     string
}

func (e StartOwed) Error() string {
	return fmt.Sprintf("the start of claim %s at generation %d is owed: %s", e.Claim, e.Generation, e.Reason)
}

func (e StartOwed) Is(target error) bool { return target == ErrStartOwed }
