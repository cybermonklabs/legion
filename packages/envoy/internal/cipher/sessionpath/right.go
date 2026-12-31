package sessionpath

import (
	"context"

	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// MemberOf classifies a represented person from the shared project-access answer.
type MemberOf func(context.Context, string) (rights.Member, error)
