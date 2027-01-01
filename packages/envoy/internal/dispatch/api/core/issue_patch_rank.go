package core

import (
	"errors"

	"time"
)

// CloseSampleAge is how old GitHub's answer about an exact branch may be when a close holds its last
// lock, and how long a close goes on without a free connection of the pool.
const CloseSampleAge = 2 * time.Second

const CloseConnectionRetryDelay = 100 * time.Millisecond

var ErrCloseBranchesOld = errors.New("the close waited until its read of an exact branch was too old")
