package sessionpath

import (
	"context"

	"github.com/sjawhar/envoy/internal/login/people/rights"
)

// MemberOf tells whether a person is a full or a limited member (projectaccess.Members).
type MemberOf func(context.Context, string) (rights.Member, error)
