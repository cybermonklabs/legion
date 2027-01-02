package goingkit

import (
	"context"
)

// ChangeWriter writes the words of a plan that the person did not give, and says how many tokens
// that took.
type ChangeWriter interface {
	Write(ctx context.Context, system, input string) (string, int, error)
}
