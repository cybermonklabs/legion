package goingkit

import (
	"errors"
)

const HeldByAnotherWords = "the issue's claim is held by someone else"

var ErrGoingMutation = errors.New("the canonical route did not match the prepared command change")
