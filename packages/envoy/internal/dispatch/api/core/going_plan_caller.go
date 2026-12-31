package core

import (
	"errors"
)

var ErrGoingMutation = errors.New("the canonical route did not match the prepared command change")
