//go:build e2e

package daemon

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type releaseTurn struct {
	seq    int
	at     time.Time
	token  claim.Token
	opens  bool
	prompt string
	call   string
	file   string
}
