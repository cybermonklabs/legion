package core

import (
	"context"
)

type CloseLockRetry struct {
	Ctx  context.Context    `json:"-" dispatch:"private"`
	Stop context.CancelFunc `json:"-" dispatch:"private"`
}
