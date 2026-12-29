package sessionpath

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

type MemberOf func(context.Context, string) (rights.Member, error)

type Right struct {
	Subject rights.Subject
}

func RightOf(context.Context, oauthwire.Introspection, MemberOf) Right {
	return Right{}
}

func (Right) Check(*people.State) error {
	return nil
}
